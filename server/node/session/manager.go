// Package session runs a node's agent conversations. Each session is an
// actor: one goroutine owns its state, its timeline and its agent process.
package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/pricing"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/git"
	"github.com/kheesu/tether/server/node/session/discussion"
	"github.com/kheesu/tether/server/node/store"

	"github.com/kheesu/tether/server/internal/l10n"
)

// Workspaces resolves workspace names to directories.
type Workspaces interface {
	Path(name string) (string, error)
}

// Attachments resolves uploaded attachment ids to files on disk, and removes
// those of a deleted session.
type Attachments interface {
	Resolve(id string) (driver.Attachment, error)
	Remove(id string) error
}

// Reviewer tracks pending file reviews per workspace directory.
type Reviewer interface {
	OnTurnStart(ctx context.Context, workspace, dir string)
	NotifyFileChange(workspace, dir string)
	OnTurnEnd(workspace, dir string)
}

// RateLimits receives passive rate-limit updates and turn-end signals from sessions.
type RateLimits interface {
	Observe(agent string, limits *nodev1.AgentRateLimits)
	OnTurnEnd(agent string)
}

// RateLimitDriver pairs an available agent id with its RateLimitReader driver.
type RateLimitDriver struct {
	ID     string
	Reader driver.RateLimitReader
}

type delegationDefault struct {
	model string
	mode  string
}

type Manager struct {
	store       *store.Store
	publish     func(*nodev1.Event)
	workspaces  Workspaces
	attachments Attachments
	reviewer    Reviewer
	rateLimits  RateLimits
	knowledge   Knowledge
	order       []string
	tokens      *TokenIssuer
	watches     *watchManager

	// probeCtx ends the probes in flight when the manager closes.
	probeCtx   context.Context
	stopProbes context.CancelFunc
	probes     sync.WaitGroup
	probing    sync.Map // driver.Driver → struct{} while its Probe runs
	closeOnce  sync.Once

	mu             sync.Mutex
	cloudImportMu  sync.Mutex
	nativeImportMu sync.Mutex
	drivers        map[string]driver.Driver
	// disabled holds the agents the settings turned off, by id.
	disabled map[string]bool
	// delegationDefaults holds per-agent default model/mode overrides for delegated sessions.
	delegationDefaults map[string]delegationDefault
	// installed holds each agent as its driver's Agent describes it, by id.
	installed map[string]*nodev1.Agent
	// agents are what clients are offered: installed, with the catalog and
	// the settings.
	agents   map[string]*nodev1.Agent
	sessions map[string]*Session
	// catalogs holds what each agent offered, as probed or told in a
	// conversation, by agent id.
	catalogs map[string]store.StoredCatalog

	// Orchestration wiring set by the node daemon & hub control bridge.
	localNodeID string
	nodeRoot    string
	cliPath     string
	socketPath  string
	remoteWatch WatchDeliverer
	// extraMCPServers are stdio MCP servers injected by enabled node plugins.
	extraMCPServers []driver.MCPServer

	// Automatic session title generation settings & backend (t3code-style).
	disableAutoTitle  bool
	titleInstructions string
	titleGen          TitleGenerator

	// Clock shared by sessions and watchManager; overridable in tests.
	clock func() time.Time
}

const catalogMaxAge = time.Hour

// probeTimeouts bound each agent's Probe. The ACP agents, which open a
// session and walk its models, get acpProbeTimeout.
var probeTimeouts = map[string]time.Duration{
	"claude": 20 * time.Second,
	"codex":  15 * time.Second,
}

const acpProbeTimeout = 45 * time.Second

// disabledReason is the unavailable_reason of an agent the settings turned off.
var disabledReason = l10n.T("Turned off in settings")

// NewManager loads the stored catalogs, settings, sessions and tasks and
// starts probing the agents. publish receives every change; order lists the
// drivers by agent id in the order agents are presented.
func NewManager(ctx context.Context, st *store.Store, publish func(*nodev1.Event), ws Workspaces, att Attachments, drivers map[string]driver.Driver, order []string) (*Manager, error) {
	catalogs, err := st.Catalogs()
	if err != nil {
		return nil, err
	}
	settings, err := st.NodeSettings()
	if err != nil {
		return nil, err
	}
	probeCtx, stopProbes := context.WithCancel(context.Background())
	m := &Manager{
		store:              st,
		publish:            publish,
		workspaces:         ws,
		attachments:        att,
		order:              order,
		tokens:             NewTokenIssuer(),
		probeCtx:           probeCtx,
		stopProbes:         stopProbes,
		drivers:            maps.Clone(drivers),
		disabled:           disabledOf(settings),
		delegationDefaults: delegationDefaultsOf(settings),
		installed:          make(map[string]*nodev1.Agent),
		agents:             make(map[string]*nodev1.Agent),
		sessions:           make(map[string]*Session),
		catalogs:           catalogs,
		disableAutoTitle:   settings.GetDisableAutoTitle(),
		titleInstructions:  settings.GetTitleInstructions(),
		clock:              time.Now,
	}
	m.titleGen = newCLITitleGenerator(m)
	m.watches = newWatchManager(m)
	m.RefreshAgents(ctx, false)
	if err := m.load(); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func disabledOf(settings *nodev1.NodeSettings) map[string]bool {
	disabled := make(map[string]bool)
	for id, a := range settings.Agents {
		disabled[id] = a.Disabled
	}
	return disabled
}

func delegationDefaultsOf(settings *nodev1.NodeSettings) map[string]delegationDefault {
	out := make(map[string]delegationDefault)
	for id, a := range settings.Agents {
		if a.DelegationModel != "" || a.DelegationMode != "" {
			out[id] = delegationDefault{model: a.DelegationModel, mode: a.DelegationMode}
		}
	}
	return out
}

// load starts the stored sessions with their tasks and watches. Their
// timelines stay in the store until they are asked for.
func (m *Manager) load() error {
	stored, err := m.store.Sessions()
	if err != nil {
		return err
	}
	storedTasks, err := m.store.Tasks()
	if err != nil {
		return err
	}
	storedWatches, err := m.store.Watches()
	if err != nil {
		return err
	}
	tasks := make(map[string][]*nodev1.Task)
	for _, t := range storedTasks {
		tasks[t.SessionID] = append(tasks[t.SessionID], t.Task)
	}
	passes, err := m.store.Passes()
	if err != nil {
		return err
	}
	for _, s := range stored {
		id := idOf(s.Session.Name)
		upgrade(s.Session)
		if migrateDiscussionSnapshot(s.Session) {
			if err := m.store.PutSession(id, s.Session, s.Handle); err != nil {
				return err
			}
		}
		if passes < timelinePasses {
			items, err := m.store.Items(id)
			if err != nil {
				return err
			}
			m.backfillSessionUsage(id, s.Session, items)
			if err := m.store.PutAttachments(id, attachmentsOf(s.Session, items)); err != nil {
				return err
			}
		}
		sess := newSession(m, s.Session, s.Handle, s.PendingContext, tasks[id])
		sess.titleLocked = true
		sess.forkFrom = s.ForkFrom
		sess.pinnedState = decodePinnedState(s.PinnedState)
		if err := sess.recover(); err != nil {
			return err
		}
		m.sessions[sess.id] = sess
		go sess.run()
	}
	if passes < timelinePasses {
		if err := m.store.SetPasses(timelinePasses); err != nil {
			return err
		}
	}
	m.watches.start(storedWatches)
	return nil
}

// timelinePasses counts the one-time passes load makes over the timelines
// older nodes stored, for what the node since keeps apart from them:
// the usage records of ended turns, and which attachments a session has.
const timelinePasses = 1

// attachmentsOf returns the attachments of the session's messages, sent or queued.
func attachmentsOf(data *nodev1.Session, items []*nodev1.Item) []string {
	var ids []string
	for _, it := range items {
		for _, a := range it.GetUser().GetAttachments() {
			ids = append(ids, a.Id)
		}
	}
	for _, q := range data.QueuedMessages {
		for _, a := range q.Attachments {
			ids = append(ids, a.Id)
		}
	}
	return ids
}

// backfillSessionUsage idempotently populates usage_records from historical
// TurnEnd timeline items created prior to usage_records persistence.
func (m *Manager) backfillSessionUsage(sessionID string, sess *nodev1.Session, items []*nodev1.Item) {
	if sess.Agent == DiscussionAgentID {
		return
	}
	model := firstNonEmpty(sess.ResolvedModel, sess.Model)
	for _, it := range items {
		end := it.GetTurnEnd()
		if end == nil || (end.InputTokens == 0 && end.OutputTokens == 0 && end.CostUsd == 0) {
			continue
		}
		turnID := it.Turn
		if turnID == "" {
			turnID = strings.TrimPrefix(it.Id, "end-")
		}
		recID := sessionID + "-" + turnID
		cost := end.CostUsd
		if cost == 0 {
			cost = pricing.EstimateUSD(model, end.InputTokens, end.OutputTokens, end.CacheReadTokens, end.CacheWriteTokens, nil)
		}
		ts := it.CreateTime
		if ts == nil {
			ts = sess.UpdateTime
		}
		if ts == nil {
			ts = sess.CreateTime
		}
		var ms int64
		if ts != nil {
			ms = ts.AsTime().UnixMilli()
		}
		var durMs int64
		if end.Duration != nil {
			durMs = end.Duration.AsDuration().Milliseconds()
		}
		rec := &nodev1.UsageRecord{
			Id:                 recID,
			Session:            sess.Name,
			Agent:              sess.Agent,
			Model:              model,
			InputTokens:        end.InputTokens,
			OutputTokens:       end.OutputTokens,
			CacheReadTokens:    end.CacheReadTokens,
			CacheWriteTokens:   end.CacheWriteTokens,
			CostUsd:            cost,
			DurationMs:         durMs,
			OutputTokensPerSec: end.OutputTokensPerSec,
			CreateTime:         ts,
		}
		if err := m.store.PutUsageIfAbsent(recID, sessionID, sess.Agent, ms, rec); err != nil {
			slog.Error("backfill usage record", "session", sessionID, "turn", turnID, "err", err)
		}
	}
}

// upgrade carries a session an older node stored to the current fields.
func upgrade(data *nodev1.Session) {
	// Claude's plan was a mode before it became Session.plan.
	if data.Agent == "claude" && data.Mode == "plan" {
		data.Mode, data.Plan = "default", true
	}
	// Claude's default model was no --model; now it is --model default.
	if data.Agent == "claude" && data.Model == "" {
		data.Model = "default"
	}
	// Paths had backslashes on Windows before the node gave them with
	// forward slashes.
	data.WorktreePath = filepath.ToSlash(data.WorktreePath)
}

// migrateDiscussionSnapshot backfills ModeSnapshot on pre-#5 discussion rooms
// from the built-in mode catalog so clients and Conn always see a snapshot.
func migrateDiscussionSnapshot(data *nodev1.Session) bool {
	if data.Agent != DiscussionAgentID || data.Discussion.ModeSnapshot != nil {
		return false
	}
	// Pre-#5 rooms were validated against the built-in presets at creation.
	data.Discussion.ModeSnapshot, _ = discussion.BuiltinMode(data.Discussion.Preset)
	return true
}

// SetNodeRoot configures the node's state root directory (for reading
// user-level discussion-modes.json).
func (m *Manager) SetNodeRoot(dir string) {
	m.mu.Lock()
	m.nodeRoot = dir
	m.mu.Unlock()
}

// NodeRoot returns the node's state root directory, or empty when unset.
func (m *Manager) NodeRoot() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nodeRoot
}

// RefreshAgents asks every driver's CLI for its version and returns the
// agents in order with their cached catalogs. Catalogs that are missing,
// stale, of another version or, with force, any, are probed again in the
// background; each new one is published as AgentsChanged.
func (m *Manager) RefreshAgents(ctx context.Context, force bool) []*nodev1.Agent {
	m.mu.Lock()
	drivers := maps.Clone(m.drivers)
	m.mu.Unlock()
	installed := make([]*nodev1.Agent, len(m.order))
	var wg sync.WaitGroup
	for i, id := range m.order {
		wg.Go(func() { installed[i] = drivers[id].Agent(ctx) })
	}
	wg.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, id := range m.order {
		// A driver set meanwhile describes itself in its Reprobe.
		if m.drivers[id] == drivers[id] {
			m.installed[id] = installed[i]
		}
		m.offer(id, force)
	}
	return m.agentList()
}

// offer makes the agent clients are offered from the installed one, its
// catalog and the settings, and probes it when it is enabled and its
// catalog is missing, stale, of another version or, with force, any.
// m.mu is held.
func (m *Manager) offer(id string, force bool) {
	a := m.installed[id]
	c, known := m.catalogs[id]
	if known {
		a = withCatalog(a, c.Agent)
	}
	if m.disabled[id] {
		a = proto.Clone(a).(*nodev1.Agent)
		a.UnavailableReason = disabledReason
	}
	m.agents[id] = a
	if a.UnavailableReason == "" && (force || !fresh(c, a.Version)) {
		m.probe(id, a.Version)
	}
}

// agentList returns the offered agents in order. m.mu is held.
func (m *Manager) agentList() []*nodev1.Agent {
	list := make([]*nodev1.Agent, 0, len(m.order))
	for _, id := range m.order {
		list = append(list, m.agents[id])
	}
	return list
}

// SetDriver makes d the agent's driver. Sessions with a running agent
// process keep it; the next process starts with d.
func (m *Manager) SetDriver(id string, d driver.Driver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drivers[id] = d
}

// SetDisabled turns off the agents in disabled and on the others, and
// publishes the agents. Agents turned off are not probed; those turned on
// are, when their catalog needs it.
func (m *Manager) SetDisabled(disabled map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled = disabled
	for _, id := range m.order {
		m.offer(id, false)
	}
	m.publishAgents()
}

// ApplySettings updates disabled agents, delegation defaults, and auto-title settings.
func (m *Manager) ApplySettings(settings *nodev1.NodeSettings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled = disabledOf(settings)
	m.delegationDefaults = delegationDefaultsOf(settings)
	m.disableAutoTitle = settings.GetDisableAutoTitle()
	m.titleInstructions = settings.GetTitleInstructions()
	for _, id := range m.order {
		m.offer(id, false)
	}
	m.publishAgents()
}

// SetExtraMCPServers replaces the plugin-supplied MCP servers attached to new
// agent processes. Running agent processes keep their existing MCP config until
// restarted.
func (m *Manager) SetExtraMCPServers(servers []driver.MCPServer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.extraMCPServers = slices.Clone(servers)
}

func (m *Manager) extraMCP() []driver.MCPServer {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.extraMCPServers)
}

// SetTitleGenerator overrides the title generator (primarily for tests).
func (m *Manager) SetTitleGenerator(gen TitleGenerator) {
	m.mu.Lock()
	m.titleGen = gen
	m.mu.Unlock()
}

func (m *Manager) titleConfig() (disabled bool, instructions string, gen TitleGenerator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.disableAutoTitle, m.titleInstructions, m.titleGen
}

func (m *Manager) availableAgentPath(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.agents[id]
	if a == nil || a.UnavailableReason != "" || a.Path == "" {
		return ""
	}
	return a.Path
}

// SetLocalNodeID records this node's hub id once the hub connects.
func (m *Manager) SetLocalNodeID(id string) {
	m.mu.Lock()
	m.localNodeID = id
	m.mu.Unlock()
}

func (m *Manager) LocalNodeID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.localNodeID
}

// SetCLIEnv configures the environment variables injected into agent
// subprocesses so they can invoke `tether-node delegate/thread`.
func (m *Manager) SetCLIEnv(cliPath, socketPath string) {
	m.mu.Lock()
	m.cliPath, m.socketPath = cliPath, socketPath
	m.mu.Unlock()
}

// SetRemoteWatchDeliverer sets the hub bridge callback for cross-node watch delivery.
func (m *Manager) SetRemoteWatchDeliverer(fn WatchDeliverer) {
	m.mu.Lock()
	m.remoteWatch = fn
	m.mu.Unlock()
}

// SetReviewer wires the per-directory review engine into session lifecycle hooks.
func (m *Manager) SetReviewer(r Reviewer) {
	m.mu.Lock()
	m.reviewer = r
	m.mu.Unlock()
}

func (m *Manager) getReviewer() Reviewer {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reviewer
}

// SetRateLimits wires the node's rate-limit tracker into session lifecycle hooks.
func (m *Manager) SetRateLimits(r RateLimits) {
	m.mu.Lock()
	m.rateLimits = r
	m.mu.Unlock()
}

func (m *Manager) getRateLimits() RateLimits {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rateLimits
}

// SetKnowledge wires the node's workspace knowledge manager for session pinning.
func (m *Manager) SetKnowledge(k Knowledge) {
	m.mu.Lock()
	m.knowledge = k
	m.mu.Unlock()
}

func (m *Manager) getKnowledge() Knowledge {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.knowledge
}

// RateLimitDrivers returns the enabled, installed agents whose driver
// implements driver.RateLimitReader, in presentation order.
func (m *Manager) RateLimitDrivers() []RateLimitDriver {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []RateLimitDriver
	for _, id := range m.order {
		if a := m.agents[id]; a == nil || a.UnavailableReason != "" {
			continue
		}
		if r, ok := m.drivers[id].(driver.RateLimitReader); ok {
			out = append(out, RateLimitDriver{ID: id, Reader: r})
		}
	}
	return out
}

// RateLimitDriver returns the RateLimitReader for id when it is installed and enabled.
func (m *Manager) RateLimitDriver(id string) driver.RateLimitReader {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.agents[id]; a == nil || a.UnavailableReason != "" {
		return nil
	}
	r, _ := m.drivers[id].(driver.RateLimitReader)
	return r
}

func (m *Manager) deliverRemoteWatch(ctx context.Context, nodeID, sessionName string, callbacks []*nodev1.WatchCallback) (bool, error) {
	m.mu.Lock()
	fn := m.remoteWatch
	m.mu.Unlock()
	if fn == nil {
		return true, connect.NewError(connect.CodeUnavailable, l10n.T("The node isn't connected to the hub control bridge yet"))
	}
	return fn(ctx, nodeID, sessionName, callbacks)
}

func (m *Manager) sessionEnv(sessionName string, hopCount int) []string {
	m.mu.Lock()
	cliPath, socketPath, localID := m.cliPath, m.socketPath, m.localNodeID
	m.mu.Unlock()
	if cliPath == "" || socketPath == "" {
		return nil
	}
	env := []string{
		"TETHER_CLI=" + cliPath,
		"TETHER_SOCKET=" + socketPath,
		"TETHER_SESSION=" + sessionName,
		"TETHER_SESSION_TOKEN=" + m.tokens.Issue(sessionName, hopCount),
	}
	if localID != "" {
		env = append(env, "TETHER_NODE="+localID)
	}
	return env
}

// IssueToken mints a session-scoped orchestration token.
func (m *Manager) IssueToken(sessionName string, hopCount int) string {
	return m.tokens.Issue(sessionName, hopCount)
}

// VerifyToken verifies a session-scoped orchestration token.
func (m *Manager) VerifyToken(token string) (CallerClaims, bool) {
	return m.tokens.Verify(token)
}

// KnownAgents returns the ids of enabled agents on this node.
func (m *Manager) KnownAgents() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]bool, len(m.agents))
	for id, a := range m.agents {
		if a.UnavailableReason == "" {
			out[id] = true
		}
	}
	return out
}

// DelegationDefault returns the configured delegation default model and mode for agentID.
func (m *Manager) DelegationDefault(agentID string) (model, mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.delegationDefaults[agentID]
	return d.model, d.mode
}

// Reprobe asks the agent's CLI again, in the background, what it is and
// what it offers, as after its driver changed.
func (m *Manager) Reprobe(id string) {
	m.mu.Lock()
	d := m.drivers[id]
	m.mu.Unlock()
	m.probes.Go(func() {
		a := d.Agent(m.probeCtx)
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.drivers[id] != d {
			return
		}
		m.installed[id] = a
		m.offer(id, true)
		m.publishAgents()
	})
}

func fresh(c store.StoredCatalog, version string) bool {
	probed := c.Agent.GetCatalogTime()
	return c.Version == version && probed != nil && time.Since(probed.AsTime()) < catalogMaxAge
}

// probe runs the agent's Probe in the background unless one already runs.
// A failed probe keeps the catalog and tells why in its warning, without
// storing it. m.mu is held.
func (m *Manager) probe(id, version string) {
	d := m.drivers[id]
	if _, running := m.probing.LoadOrStore(d, struct{}{}); running {
		return
	}
	m.probes.Go(func() {
		ctx, cancel := context.WithTimeout(m.probeCtx, cmp.Or(probeTimeouts[id], acpProbeTimeout))
		defer cancel()
		probed, err := d.Probe(ctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		// Under the lock that shows its catalog: whoever sees that a probe
		// came in can start the next one.
		m.probing.Delete(d)
		// What a replaced driver's CLI offers is not the agent's any more.
		if m.drivers[id] != d {
			return
		}
		a := m.agents[id]
		if err != nil {
			c := catalogOf(a)
			c.Warning = fmt.Sprintf(l10n.T("Can't read %s's model list: %v"), a.Title, err)
			m.catalogs[id] = store.StoredCatalog{Version: m.catalogs[id].Version, Agent: c}
			m.setCatalog(id, c)
			return
		}
		c := catalogOf(probed)
		c.CatalogTime = timestamppb.Now()
		m.putCatalog(id, version, c)
	})
}

// learn records what an agent offered in a conversation. Models that come
// without options keep the options known for them. Known options keep their
// defaults: a conversation tells the values it runs with, which are its own
// choices, not what every other session starts with.
func (m *Manager) learn(agentID string, cat driver.Catalog) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.agents[agentID]
	known := catalogOf(a)
	c := catalogOf(a)
	if cat.Models != nil {
		c.Models = keepKnown(cat.Models, known.Models)
	}
	if cat.Modes != nil {
		c.Modes = cat.Modes
	}
	if cat.Options != nil {
		c.Options = keepDefaults(cat.Options, known.Options)
	}
	if proto.Equal(c, known) {
		return
	}
	m.putCatalog(agentID, a.Version, c)
}

// putCatalog stores the agent's catalog and publishes it. m.mu is held.
func (m *Manager) putCatalog(id, version string, c *nodev1.Agent) {
	if err := m.store.PutCatalog(id, version, c); err != nil {
		slog.Error("persist catalog", "agent", id, "err", err)
	}
	m.catalogs[id] = store.StoredCatalog{Version: version, Agent: c}
	m.setCatalog(id, c)
}

// setCatalog gives the agent the catalog and publishes the agents. m.mu is held.
func (m *Manager) setCatalog(id string, c *nodev1.Agent) {
	// Agents in the map may be read by a response being sent; replace, not change.
	m.agents[id] = withCatalog(m.agents[id], c)
	m.publishAgents()
}

// publishAgents publishes the offered agents. m.mu is held.
func (m *Manager) publishAgents() {
	m.publish(&nodev1.Event{Kind: &nodev1.Event_Agents{Agents: &nodev1.AgentsChanged{Agents: m.agentList()}}})
}

// catalogOf keeps the fields of a that probing and conversations decide.
func catalogOf(a *nodev1.Agent) *nodev1.Agent {
	return &nodev1.Agent{
		Models:       a.Models,
		Modes:        a.Modes,
		Options:      a.Options,
		DefaultModel: a.DefaultModel,
		DefaultMode:  a.DefaultMode,
		SupportsPlan: a.SupportsPlan,
		CustomModels: a.CustomModels,
		Commands:     a.Commands,
		Warning:      a.Warning,
		CatalogTime:  a.CatalogTime,
	}
}

// withCatalog returns a copy of the installed agent with the catalog's fields.
func withCatalog(installed, c *nodev1.Agent) *nodev1.Agent {
	a := proto.Clone(installed).(*nodev1.Agent)
	a.Models, a.Modes, a.Options = c.Models, c.Modes, c.Options
	a.DefaultModel, a.DefaultMode = c.DefaultModel, c.DefaultMode
	a.SupportsPlan, a.CustomModels = c.SupportsPlan, c.CustomModels
	a.Commands, a.Warning, a.CatalogTime = c.Commands, c.Warning, c.CatalogTime
	return a
}

// keepKnown gives the models the options, or the defaults, known for them.
func keepKnown(models, known []*nodev1.AgentModel) []*nodev1.AgentModel {
	out := make([]*nodev1.AgentModel, len(models))
	for i, model := range models {
		k := find(known, model.Id).GetOptions()
		model = proto.Clone(model).(*nodev1.AgentModel)
		if len(model.Options) == 0 {
			model.Options = k
		}
		model.Options = keepDefaults(model.Options, k)
		out[i] = model
	}
	return out
}

// keepDefaults gives the options the defaults known for them, where they
// still allow those.
func keepDefaults(options, known []*nodev1.AgentOption) []*nodev1.AgentOption {
	out := make([]*nodev1.AgentOption, len(options))
	for i, o := range options {
		if k := find(known, o.Id); k != nil && k.DefaultValue != o.DefaultValue && allows(o, k.DefaultValue) {
			o = proto.Clone(o).(*nodev1.AgentOption)
			o.DefaultValue = k.DefaultValue
		}
		out[i] = o
	}
	return out
}

// Interactive returns an agent and the command line of its own interactive CLI.
func (m *Manager) Interactive(id string) (*nodev1.Agent, []string, error) {
	if id == DiscussionAgentID {
		return nil, nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Discussion rooms have no interactive terminal"))
	}
	agent, err := m.agent(id)
	if err != nil {
		return nil, nil, err
	}
	if agent.UnavailableReason != "" {
		return nil, nil, connect.NewError(connect.CodeFailedPrecondition, agent.UnavailableReason)
	}
	return agent, m.driver(id).Interactive(), nil
}

func (m *Manager) driver(id string) driver.Driver {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.drivers[id]
}

func (m *Manager) agent(id string) (*nodev1.Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.agents[id]
	if !ok {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "unknown agent %q", id)
	}
	return a, nil
}

// all returns the sessions; one may be deleted by the time it is asked.
func (m *Manager) all() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Values(m.sessions))
}

func (m *Manager) List() []*nodev1.Session {
	sessions := m.all()
	out := make([]*nodev1.Session, 0, len(sessions))
	for _, s := range sessions {
		// A session deleted since the lock was released has no snapshot.
		if snap := s.snapshot(); snap != nil {
			out = append(out, snap)
		}
	}
	return out
}

// InWorkspace tells whether any session runs in the workspace.
func (m *Manager) InWorkspace(workspace string) bool {
	for _, s := range m.List() {
		if s.Workspace == workspace {
			return true
		}
	}
	return false
}

func (m *Manager) Get(name string) (*Session, error) {
	id, ok := ids.ID("sessions", name)
	if !ok {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not a session name", name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, connect.Errorf(connect.CodeNotFound, "%s not found", name)
	}
	return s, nil
}

func (m *Manager) Create(ctx context.Context, req *nodev1.CreateSessionRequest) (*nodev1.Session, error) {
	if req.Agent == DiscussionAgentID {
		return m.createDiscussion(ctx, req)
	}
	return m.createSession(ctx, req, true)
}

func (m *Manager) createSession(ctx context.Context, req *nodev1.CreateSessionRequest, resolveParent bool) (*nodev1.Session, error) {
	// gitCtx runs the worktree's git commands on the workspace's machine.
	gitCtx, wsPath, err := m.at(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	agent, err := m.agent(req.Agent)
	if err != nil {
		return nil, err
	}
	if loc, ok := m.workspaces.(Locator); ok && !agent.RemoteWorkspaces {
		id, _, err := loc.Location(req.Workspace)
		if err != nil {
			return nil, err
		}
		if id != "" && id != "local" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, cmp.Or(agent.RemoteUnavailableReason, driver.ErrRemoteUnsupported.Error()))
		}
	}
	if agent.UnavailableReason != "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, agent.UnavailableReason)
	}

	// Resolve model and mode: delegated sessions apply settings overrides and
	// default to the target agent's auto posture when explicit values are omitted.
	// Discussion participants pass resolveParent=false with mode/plan already
	// resolved via ResolveDiscussionMode (also avoiding calling back into the
	// room session actor during shutdown).
	model := req.Model
	mode := req.Mode
	plan := req.Plan
	if resolveParent && req.Parent != nil {
		defModel, defMode := m.DelegationDefault(agent.Id)
		var parentAgent, parentMode string
		if req.Parent.NodeId == "" || req.Parent.NodeId == m.LocalNodeID() {
			if ps, err := m.Get(req.Parent.Session); err == nil {
				if snap, serr := ps.Snapshot(ctx); serr == nil && snap != nil {
					parentAgent, parentMode = snap.Agent, snap.Mode
				}
			}
		}
		model = ResolveDelegationModel(agent, model, defModel)
		mode = ResolveDelegationMode(agent, mode, defMode, parentAgent, parentMode)
	}

	want := driver.Settings{
		Model:   firstNonEmpty(model, agent.DefaultModel),
		Mode:    firstNonEmpty(mode, agent.DefaultMode),
		Plan:    plan && agent.SupportsPlan,
		Options: req.Options,
	}
	if err := validate(agent, driver.Settings{}, want); err != nil {
		return nil, err
	}
	resolved, err := m.resolveAttachments(req.Attachments)
	if err != nil {
		return nil, err
	}

	var wtPath, wtBranch string
	var createdWT bool
	hasWTBranch := strings.TrimSpace(req.WorktreeBranch) != ""
	hasWTPath := req.WorktreePath != ""
	if hasWTBranch && hasWTPath {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("worktree_branch and worktree_path can't both be given"))
	}
	if hasWTBranch {
		wt, err := git.CreateWorktree(gitCtx, wsPath, req.WorktreeBranch, req.WorktreeBase)
		if err != nil {
			return nil, err
		}
		wtPath, wtBranch, createdWT = wt.Path, wt.Branch, true
	} else if hasWTPath {
		wt, err := git.ResolveWorktree(gitCtx, wsPath, req.WorktreePath)
		if err != nil {
			return nil, err
		}
		wtPath, wtBranch = wt.Path, wt.Branch
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = titleFrom(req.Text, resolved)
	}
	now := timestamppb.Now()
	data := &nodev1.Session{
		Name:           ids.Name("sessions", ids.New()),
		Workspace:      req.Workspace,
		Agent:          agent.Id,
		Model:          want.Model,
		Mode:           want.Mode,
		Plan:           want.Plan,
		Options:        want.Options,
		Title:          title,
		State:          nodev1.SessionState_SESSION_STATE_IDLE,
		CreateTime:     now,
		UpdateTime:     now,
		Parent:         proto.Clone(req.Parent).(*nodev1.SessionParent),
		WorktreePath:   filepath.ToSlash(wtPath),
		WorktreeBranch: wtBranch,
		Handoff:        proto.Clone(req.Handoff).(*nodev1.SessionHandoff),
		ReadOnly:       req.ReadOnly,
	}
	s := newSession(m, data, "", req.PendingContext, nil)
	s.titleLocked = strings.TrimSpace(req.Title) != ""
	if err := m.store.PutSession(s.id, data, ""); err != nil {
		if createdWT {
			_ = git.RemoveWorktree(gitCtx, wsPath, wtPath, false, false)
		}
		return nil, err
	}
	if err := cmp.Or(m.store.PutPendingContext(s.id, req.PendingContext), m.store.PutAttachments(s.id, req.Attachments)); err != nil {
		_ = m.store.DeleteSession(s.id)
		if createdWT {
			_ = git.RemoveWorktree(gitCtx, wsPath, wtPath, false, false)
		}
		return nil, err
	}
	m.mu.Lock()
	m.sessions[s.id] = s
	m.mu.Unlock()
	go s.run()
	m.publish(&nodev1.Event{Kind: &nodev1.Event_Session{Session: &nodev1.SessionChanged{Session: proto.Clone(data).(*nodev1.Session)}}})
	if req.Text != "" || len(resolved) > 0 {
		// A first message that fails leaves the session FAILED with the
		// error, which the client opens it to show.
		s.sendResolved(ctx, req.Text, resolved)
	}
	return s.snapshot(), nil
}

// BuildHandoffContext deterministically packages a session's completed turns
// into a 16 KB handoff context block without invoking any LLM.
func (m *Manager) BuildHandoffContext(ctx context.Context, req *nodev1.BuildHandoffContextRequest) (*nodev1.BuildHandoffContextResponse, error) {
	s, err := m.Get(req.Session)
	if err != nil {
		return nil, err
	}
	view, err := s.View(ctx, 0)
	if err != nil {
		return nil, err
	}
	cwd := view.Session.WorktreePath
	if cwd == "" {
		cwd, _ = m.workspaces.Path(view.Session.Workspace)
	}
	srcNode := firstNonEmpty(req.SourceNodeId, m.LocalNodeID())
	text, meta, err := BuildHandoff(HandoffInput{
		SourceNodeID:  srcNode,
		SourceSession: view.Session.Name,
		SourceAgent:   view.Session.Agent,
		SourceModel:   firstNonEmpty(view.Session.ResolvedModel, view.Session.Model),
		SourceCwd:     cwd,
		TargetAgent:   req.TargetAgent,
		TargetModel:   req.TargetModel,
		CutoffTurn:    int(req.CutoffTurn),
		Items:         view.Items,
	})
	if err != nil {
		return nil, err
	}
	return &nodev1.BuildHandoffContextResponse{
		ContextText:     text,
		Handoff:         meta,
		SourceWorkspace: view.Session.Workspace,
	}, nil
}

// Handoff creates a new session on this node seeded with the deterministic
// handoff context packaged from source_session.
func (m *Manager) Handoff(ctx context.Context, req *nodev1.HandoffSessionRequest) (*nodev1.Session, error) {
	built, err := m.BuildHandoffContext(ctx, &nodev1.BuildHandoffContextRequest{
		Session:     req.SourceSession,
		CutoffTurn:  req.CutoffTurn,
		TargetAgent: req.TargetAgent,
		TargetModel: req.TargetModel,
	})
	if err != nil {
		return nil, err
	}
	src, err := m.Get(req.SourceSession)
	if err != nil {
		return nil, err
	}
	snap := src.snapshot()
	if snap == nil {
		return nil, connect.NewError(connect.CodeNotFound, l10n.T("The source session no longer exists"))
	}
	ws := firstNonEmpty(req.TargetWorkspace, built.SourceWorkspace)
	title := snap.Title
	if title == "" {
		title = l10n.T("Handoff session")
	}
	return m.Create(ctx, &nodev1.CreateSessionRequest{
		Workspace:      ws,
		Agent:          req.TargetAgent,
		Model:          req.TargetModel,
		Mode:           req.TargetMode,
		Options:        req.TargetOptions,
		Title:          title,
		Handoff:        built.Handoff,
		PendingContext: built.ContextText,
	})
}

func (m *Manager) ReadSummary(ctx context.Context, req *nodev1.ReadSessionSummaryRequest) (*nodev1.ReadSessionSummaryResponse, error) {
	s, err := m.Get(req.Session)
	if err != nil {
		return nil, err
	}
	return s.Summary(ctx, req)
}

func (m *Manager) now() time.Time {
	m.mu.Lock()
	fn := m.clock
	m.mu.Unlock()
	return fn()
}

func (m *Manager) setClock(fn func() time.Time) {
	m.mu.Lock()
	m.clock = fn
	m.mu.Unlock()
}

func (m *Manager) Watch(ctx context.Context, req *nodev1.WatchSessionRequest) (*nodev1.WatchSessionResponse, error) {
	return m.watches.Register(ctx, req)
}

func (m *Manager) Unwatch(req *nodev1.UnwatchSessionRequest) (*nodev1.UnwatchSessionResponse, error) {
	return m.watches.Unwatch(req)
}

func (m *Manager) ListWatches(notifySession string) []*nodev1.SessionWatch {
	return m.watches.List(notifySession)
}

func (m *Manager) DeliverWatchNotice(ctx context.Context, sessionName string, callbacks []*nodev1.WatchCallback) (bool, error) {
	s, err := m.Get(sessionName)
	if err != nil {
		return false, err
	}
	return s.SendWatchNotice(ctx, callbacks)
}

func (m *Manager) resolveAttachments(ids []string) ([]driver.Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]driver.Attachment, len(ids))
	for i, id := range ids {
		att, err := m.attachments.Resolve(id)
		if err != nil {
			return nil, err
		}
		out[i] = att
	}
	return out, nil
}

func (m *Manager) Delete(ctx context.Context, name string, removeWorktree bool) error {
	s, err := m.Get(name)
	if err != nil {
		return err
	}
	snap := s.snapshot()
	if snap == nil {
		return connect.NewError(connect.CodeNotFound, "session not found")
	}
	var repoDir string
	gitCtx := ctx
	if removeWorktree && snap.WorktreePath != "" {
		gitCtx, repoDir, err = m.at(ctx, snap.Workspace)
		if err != nil {
			return err
		}
		// Pre-check cleanly before stopping/deleting so a dirty worktree leaves the session intact.
		if err := git.CheckWorktreeClean(gitCtx, snap.WorktreePath); err != nil {
			return err
		}
	}
	// Out of the map first: the caller that takes the session out is the one
	// to delete it, and another Delete of it finds it gone. Then stop the
	// agent subprocess BEFORE removing its worktree directory.
	m.mu.Lock()
	_, listed := m.sessions[s.id]
	delete(m.sessions, s.id)
	m.mu.Unlock()
	if !listed {
		return connect.Errorf(connect.CodeNotFound, "%s not found", name)
	}
	s.stop()
	m.watches.OnSessionDeleted(name)
	var archiveErr error
	if snap.Agent == DiscussionAgentID {
		archiveErr = m.archiveDiscussionParticipants(ctx, name, snap.Discussion)
	}
	own, err := m.store.OwnAttachments(s.id)
	if err != nil {
		return err
	}
	if err := m.store.DeleteSession(s.id); err != nil {
		return err
	}
	m.publish(&nodev1.Event{Kind: &nodev1.Event_SessionRemoved{SessionRemoved: &nodev1.SessionRemoved{Name: name}}})
	for _, id := range own {
		if err := m.attachments.Remove(id); err != nil {
			slog.Error("remove attachment", "session", s.id, "attachment", id, "err", err)
		}
	}
	// The worktree goes last: one that cannot be removed leaves its directory
	// behind, not a session that is stopped but still listed.
	if removeWorktree && snap.WorktreePath != "" {
		if err := git.RemoveWorktree(gitCtx, repoDir, snap.WorktreePath, false, false); err != nil {
			var kept *connect.Error // which says the directory was kept, and why
			errors.As(err, &kept)
			return connect.Errorf(kept.Code(), l10n.T("Session deleted. %s"), kept.Message())
		}
	}
	if archiveErr != nil {
		return connect.Errorf(connect.CodeInternal, l10n.T("The discussion room was deleted, but some participants couldn't be archived: %v"), archiveErr)
	}
	return nil
}

// Close stops the probes, watch manager and every session's agent process.
// The Shutdown RPC and the daemon's exit both call it.
func (m *Manager) Close() {
	m.closeOnce.Do(func() {
		m.stopProbes()
		m.probes.Wait()
		if m.watches != nil {
			m.watches.close()
		}
		var wg sync.WaitGroup
		for _, s := range m.all() {
			wg.Go(s.stop)
		}
		wg.Wait()
	})
}

func (m *Manager) persistItem(sessionID string, it *nodev1.Item) {
	if err := m.store.PutItem(sessionID, it); err != nil {
		slog.Error("persist item", "session", sessionID, "item", it.Id, "err", err)
	}
}

func (m *Manager) persistSession(id string, data *nodev1.Session, handle string) {
	if err := m.store.PutSession(id, data, handle); err != nil {
		slog.Error("persist session", "session", id, "err", err)
	}
}

// validate checks the settings that change from prev to next against what
// the agent is known to offer; an agent that has not told its choices yet
// accepts any. Settings that stay are not checked again, so a session keeps
// working after its agent stopped offering them.
func validate(agent *nodev1.Agent, prev, next driver.Settings) error {
	if len(agent.Models) == 0 && len(agent.Modes) == 0 {
		return nil
	}
	if next.Model != prev.Model && len(agent.Models) > 0 && !agent.CustomModels && find(agent.Models, next.Model) == nil {
		return connect.Errorf(connect.CodeInvalidArgument, "%s has no model %q", agent.Title, next.Model)
	}
	if next.Mode != prev.Mode && len(agent.Modes) > 0 && find(agent.Modes, next.Mode) == nil {
		return connect.Errorf(connect.CodeInvalidArgument, "%s has no mode %q", agent.Title, next.Mode)
	}
	if next.Plan && !prev.Plan && !agent.SupportsPlan {
		return connect.Errorf(connect.CodeInvalidArgument, "%s has no plan mode", agent.Title)
	}
	options := optionsOf(agent, next.Model)
	for id, v := range next.Options {
		if next.Model == prev.Model && prev.Options[id] == v {
			continue
		}
		o := find(options, id)
		if o == nil {
			return connect.Errorf(connect.CodeInvalidArgument, "%s has no option %q for model %q", agent.Title, id, next.Model)
		}
		if !allows(o, v) {
			return connect.Errorf(connect.CodeInvalidArgument, "option %q has no value %q", id, v)
		}
	}
	return nil
}

// effective completes the settings with the default of every option the
// model and the agent have, as drivers expect them.
func effective(agent *nodev1.Agent, s driver.Settings) driver.Settings {
	options := make(map[string]string)
	for _, o := range optionsOf(agent, s.Model) {
		options[o.Id] = o.DefaultValue
	}
	maps.Copy(options, s.Options)
	s.Options = options
	return s
}

// prune keeps the options the model has too, with a value it allows, as
// a session switching to it does.
func prune(agent *nodev1.Agent, model string, options map[string]string) map[string]string {
	if len(agent.Models) == 0 {
		return options
	}
	defined := optionsOf(agent, model)
	kept := make(map[string]string)
	for id, v := range options {
		if o := find(defined, id); o != nil && allows(o, v) {
			kept[id] = v
		}
	}
	return kept
}

// optionsOf returns the options of the model and those of the agent.
func optionsOf(agent *nodev1.Agent, model string) []*nodev1.AgentOption {
	return slices.Concat(find(agent.Models, model).GetOptions(), agent.Options)
}

func allows(o *nodev1.AgentOption, v string) bool {
	if len(o.Choices) == 0 {
		return v == "true" || v == "false"
	}
	return find(o.Choices, v) != nil
}

// find returns the element of list with the id, or nil.
func find[T interface{ GetId() string }](list []T, id string) T {
	var none T
	for _, v := range list {
		if v.GetId() == id {
			return v
		}
	}
	return none
}

func hasID[T any](list []T, id string, idOf func(T) string) bool {
	for _, v := range list {
		if idOf(v) == id {
			return true
		}
	}
	return false
}

const titleRunes = 48

// titleFrom names a session after the first line of its first message, or its
// first attachment when the message carries no text.
func titleFrom(text string, attachments []driver.Attachment) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if line == "" && len(attachments) > 0 {
		line = attachments[0].Name
	}
	if line == "" {
		return l10n.T("New session")
	}
	if utf8.RuneCountInString(line) <= titleRunes {
		return line
	}
	return string([]rune(line)[:titleRunes]) + "…"
}

func idOf(name string) string {
	id, _ := ids.ID("sessions", name)
	return id
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
