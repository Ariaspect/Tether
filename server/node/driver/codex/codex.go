// Package codex drives `codex app-server`, Codex's JSON-RPC protocol for
// rich clients.
package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/codex/cloud"
	"github.com/kheesu/tether/server/node/driver/proc"
	"github.com/kheesu/tether/server/node/driver/rpc"

	"github.com/kheesu/tether/server/internal/l10n"
)

type Driver struct {
	// Bin is the codex executable.
	Bin string
}

// New runs command, or codex when it is empty.
func New(command string) *Driver { return &Driver{Bin: cmp.Or(command, "codex")} }

func (d *Driver) Interactive() []string { return []string{d.Bin} }

func (d *Driver) InteractiveResumeArgs(handle string) []string {
	return []string{"resume", handle}
}

func (d *Driver) CloudConversations(ctx context.Context) ([]driver.CloudConversation, error) {
	return cloud.Conversations(ctx)
}

func (d *Driver) ConnectCloud(handle string) (driver.Conn, error) { return cloud.Connect(handle) }

func (d *Driver) Agent(ctx context.Context) *nodev1.Agent {
	agent := &nodev1.Agent{Id: "codex", Title: "Codex", Modes: modes, DefaultMode: "default"}
	path, err := exec.LookPath(d.Bin)
	if err == nil {
		agent.Path = filepath.ToSlash(path)
		agent.Version, err = proc.Version(ctx, path)
	}
	if err != nil {
		agent.UnavailableReason = proc.Unavailable(d.Bin, err)
	}
	driver.CheckRemote(agent)
	return agent
}

func (d *Driver) Start(ctx context.Context, spec driver.Spec) (driver.Conn, error) {
	if spec.Remote != nil {
		if err := driver.ValidateRemote(d.Agent(ctx), spec.Remote); err != nil {
			return nil, err
		}
		spec.ExtraMCPServers = nil
	}
	if spec.Remote == nil && spec.TrackNativeTurns && spec.Resume != "" {
		socket, err := localAppServerSocket()
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(socket); err == nil || spec.UseSharedCodex {
			return startShared(ctx, socket, spec)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if spec.Remote == nil && spec.InteractiveServer {
		return d.startInteractiveServer(ctx, spec)
	}
	argv := []string{"app-server"}
	if spec.Remote != nil {
		for _, feature := range []string{"hooks", "plugins", "apps", "multi_agent", "multi_agent_v2", "shell_tool", "view_image", "unified_exec", "shell_snapshot", "in_app_browser"} {
			argv = append(argv, "-c", "features."+feature+"=false")
		}
	}
	p, err := proc.StartWithEnv(spec.Cwd, spec.Env, d.Bin, argv...)
	if err != nil {
		return nil, err
	}
	return start(p, spec), nil
}

// handshakeTimeout bounds initialize and thread/start, which hang when
// app-server cannot reach its backend.
var handshakeTimeout = 60 * time.Second

// process is the part of proc.Process a conn uses.
type process interface {
	rpc.Writer
	ReadLines(fn func(line []byte) error) error
	Wait() error
	Exited() <-chan struct{}
	Close() error
}

type conn struct {
	connID string
	p      process
	peer   *rpc.Peer
	spec   driver.Spec
	events chan driver.Event
	err    error

	// emitters counts the goroutines besides run that may emit; run closes
	// events only after they are done.
	emitters sync.WaitGroup
	emitMu   sync.Mutex
	emitDone bool

	ready    chan struct{}
	readyErr error
	shared   *sharedTurnEvents
	endpoint string
	// Written before ready is closed.
	threadID    string
	threadModel string // what thread/start chose when the settings name no model
	summary     string

	mu         sync.Mutex
	settings   driver.Settings
	pending    map[string]pending // prompt item id → request
	turnID     string
	turnActive bool
	skills     map[string]string       // skill name → path
	tasks      map[string]*nodev1.Task // by the agent's id, see tasks.go
	outputs    map[string]*tail        // command item id → output, of running commands and tasks

	// Serialize live notifications and prompts with child turn snapshots.
	// RPC replies must stay dispatchable while a snapshot is in flight.
	dispatchMu       sync.Mutex
	activities       map[string]string // child thread -> latest activity item ID
	items            map[string]*nodev1.Item
	reasoningSummary map[string]bool // reasoning item ids that received summaryTextDelta
	usage            tokenUsage      // of the last model call in this turn
	usageTotal       tokenUsage      // cumulative thread totals
	turnBaseline     tokenUsage      // cumulative totals at the start of the current turn
	hasTotal         bool
	hasBaseline      bool
	failure          string // the error Codex reported for this turn, given up on
	limited          bool   // that error was the account's usage limit
	// limits are the account's rate limits Codex last reported.
	limits *nodev1.AgentRateLimits
}

// pending is a request of Codex that waits for the person.
type pending struct {
	request  json.RawMessage
	toolItem string
	reply    func(prompt *nodev1.Prompt, option string) (any, error)
}

func newConn(p process, spec driver.Spec) *conn {
	return &conn{
		connID:     ids.New()[:8],
		p:          p,
		peer:       rpc.New(p, p.Exited(), ""),
		spec:       spec,
		events:     make(chan driver.Event, 256),
		ready:      make(chan struct{}),
		settings:   spec.Settings,
		pending:    make(map[string]pending),
		tasks:      make(map[string]*nodev1.Task),
		outputs:    make(map[string]*tail),
		items:      make(map[string]*nodev1.Item),
		activities: make(map[string]string),
	}
}

func start(p process, spec driver.Spec) *conn {
	c := newConn(p, spec)
	c.start()
	return c
}

func (c *conn) start() {
	go c.run()
	c.goEmit(c.handshake)
}

func (c *conn) Events() <-chan driver.Event { return c.events }
func (c *conn) Err() error                  { return c.err }

func (c *conn) run() {
	readErr := c.p.ReadLines(c.handle)
	if readErr != nil {
		c.p.Close()
	}
	waitErr := c.p.Wait()
	c.emitMu.Lock()
	c.emitDone = true
	c.emitMu.Unlock()
	c.emitters.Wait()
	c.err = errors.Join(c.readyErr, readErr, waitErr)
	close(c.events)
}

// goEmit runs f on its own goroutine, which may emit until f returns. Once
// run stopped waiting for emitters there is no one to tell, and f does not run.
func (c *conn) goEmit(f func()) {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	if c.emitDone {
		return
	}
	c.emitters.Add(1)
	go func() {
		defer c.emitters.Done()
		f()
	}()
}

func (c *conn) handshake() {
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()
	res, err := c.startThread(ctx)
	if err != nil {
		c.readyErr = err
		close(c.ready)
		c.p.Close()
		return
	}
	close(c.ready)
	c.emit(driver.Handle{Value: c.threadID})
	c.emit(c.selection(res))
	if c.spec.Remote == nil {
		c.loadSkills()
	}
}

func (c *conn) startThread(ctx context.Context) (*threadResponse, error) {
	if err := initialize(ctx, c.peer); err != nil {
		return nil, err
	}
	var cfg configReadResponse
	if err := callInto(ctx, c.peer, "config/read", configReadParams{Cwd: c.spec.Cwd}, &cfg); err != nil {
		return nil, err
	}
	method := "thread/start"
	if c.spec.Resume != "" {
		method = "thread/resume"
	}
	var res *threadResponse
	if c.shared != nil {
		var err error
		res, err = resumeSharedThread(ctx, c.peer, c.spec.Resume)
		if err != nil {
			return nil, err
		}
	} else {
		res = new(threadResponse)
		params := threadParams(c.spec.Cwd, c.spec.Resume, c.spec.Settings)
		if r := c.spec.Remote; r != nil {
			name, command, args := r.MCPServer()
			params.Sandbox = "read-only"
			params.DeveloperInstructions = r.Prompt("target MCP")
			if method == "thread/start" {
				params.Environments = []string{}
			}
			servers := map[string]any{}
			for key := range cfg.Config.MCPServers {
				if key == name {
					return nil, errors.New("a configured MCP server conflicts with Tether target")
				}
				servers[key] = map[string]any{"enabled": false}
			}
			servers[name] = map[string]any{"command": command, "args": args, "required": true}
			params.Config = map[string]any{"mcp_servers": servers, "features": map[string]any{"multi_agent": false, "apps": false, "hooks": false}}
		}
		if err := callInto(ctx, c.peer, method, params, res); err != nil {
			return nil, err
		}
	}
	if c.spec.StrictResume && c.spec.Resume != "" && !c.spec.Fork && res.Thread.ID != c.spec.Resume {
		return nil, errors.New(l10n.T("The agent could not resume the linked conversation"))
	}
	c.threadID, c.threadModel = res.Thread.ID, res.Model
	c.summary = "auto"
	if cfg.Config.ModelReasoningSummary != nil {
		c.summary = *cfg.Config.ModelReasoningSummary
	}
	return res, nil
}

// selection reports what Codex chose where the settings chose nothing; the
// settings themselves take effect with the first turn.
func (c *conn) selection(res *threadResponse) driver.Selection {
	s := c.spec.Settings
	sel := driver.Selection{ResolvedModel: res.Model, Options: map[string]string{}}
	if s.Model == "" {
		sel.Model = res.Model
	}
	if _, set := s.Options[optEffort]; !set && res.ReasoningEffort != "" {
		sel.Options[optEffort] = res.ReasoningEffort
	}
	if _, set := s.Options[optServiceTier]; !set && res.ServiceTier != "" {
		sel.Options[optServiceTier] = res.ServiceTier
	}
	return sel
}

// handshaken tells, without waiting, whether the thread is open.
func (c *conn) handshaken() bool {
	select {
	case <-c.ready:
		return c.readyErr == nil
	default:
		return false
	}
}

func (c *conn) Send(in driver.Input) error {
	c.goEmit(func() {
		<-c.ready
		if c.readyErr != nil {
			return
		}
		c.mu.Lock()
		s := c.settings
		c.mu.Unlock()
		method, params := c.turnRequest(in, s)
		if c.shared != nil {
			c.sendShared(method, params)
			return
		}
		raw, err := c.peer.Call(method, params)
		if errors.Is(err, rpc.ErrExited) {
			// The session ends the turn of an agent that exited, and tells why.
			return
		}
		if err != nil {
			c.emit(driver.TurnEnded{Err: fmt.Errorf("codex %s: %w", method, err)})
			return
		}
		// thread/compact/start answers no turn; turn/started tells it.
		var res turnNotification
		json.Unmarshal(raw, &res)
		if res.Turn.ID != "" {
			c.setTurn(res.Turn.ID)
		}
	})
	return nil
}

// Interrupt stops the turn, or the process while the thread is not open yet.
func (c *conn) Interrupt() error {
	if !c.handshaken() {
		if c.shared != nil {
			return errors.New(l10n.T("Codex has not started Tether's turn yet"))
		}
		return c.p.Close()
	}
	c.mu.Lock()
	turnID := ""
	if c.turnActive {
		turnID = c.turnID
	}
	c.mu.Unlock()
	if c.shared != nil && turnID == "" {
		return errors.New(l10n.T("Codex has not started Tether's turn yet"))
	}
	c.goEmit(func() {
		if _, err := c.peer.Call("turn/interrupt", turnInterruptParams{ThreadID: c.threadID, TurnID: turnID}); err != nil {
			c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_ERROR, l10n.T("Interrupt failed:")+err.Error()))
		}
	})
	return nil
}

// Steer injects follow-up input into the currently running turn via turn/steer.
func (c *conn) Steer(in driver.Input) error {
	if !c.handshaken() {
		return errors.New("codex thread is not open yet")
	}
	c.mu.Lock()
	turnID := ""
	if c.turnActive {
		turnID = c.turnID
	}
	c.mu.Unlock()
	if turnID == "" {
		return errors.New("no active codex turn to steer")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := c.peer.CallContext(ctx, "turn/steer", turnSteerParams{
		ThreadID:       c.threadID,
		ExpectedTurnID: turnID,
		Input:          c.buildUserInputs(in),
	})
	return err
}

// Fork creates a native Codex branch of the current thread via thread/fork.
func (c *conn) Fork(ctx context.Context) (string, error) {
	if !c.handshaken() || c.threadID == "" {
		return "", errors.New("codex thread is not open")
	}
	var res threadResponse
	if err := callInto(ctx, c.peer, "thread/fork", threadForkParams{ThreadID: c.threadID}, &res); err != nil {
		return "", err
	}
	if res.Thread.ID == "" {
		return "", errors.New("codex thread/fork returned empty thread id")
	}
	return res.Thread.ID, nil
}

// turnsPage is how many turns Rollback asks Codex for at a time.
const turnsPage = 100

// Rollback drops the last numTurns turns from the active Codex thread.
// Codex reverts a thread to before a turn it names, so the turns are counted
// off its list, latest first.
func (c *conn) Rollback(ctx context.Context, numTurns int) error {
	if !c.handshaken() || c.threadID == "" {
		return errors.New("codex thread is not open")
	}
	if numTurns <= 0 {
		return nil
	}
	var before string
	var cursor *string
	for left := numTurns; left > 0; {
		var page threadTurnsListResponse
		if err := callInto(ctx, c.peer, "thread/turns/list", threadTurnsListParams{
			ThreadID:      c.threadID,
			Cursor:        cursor,
			Limit:         min(left, turnsPage),
			SortDirection: "desc",
			ItemsView:     "notLoaded",
		}, &page); err != nil {
			return err
		}
		for _, turn := range page.Data[:min(left, len(page.Data))] {
			before = turn.ID
			left--
		}
		if cursor = page.NextCursor; left > 0 && (cursor == nil || len(page.Data) == 0) {
			return fmt.Errorf("codex thread has %d turns fewer than the %d to drop", left, numTurns)
		}
	}
	_, err := c.peer.CallContext(ctx, "thread/revert", threadRevertParams{ThreadID: c.threadID, BeforeTurnID: before})
	return err
}

// Apply changes the open thread right away and, once Codex took s, keeps it
// for the turns to come, which carry all of it. Before the thread is open
// the first turn carries s. On older app-server builds that do not implement
// thread/settings/update (-32601), settings are kept for the next turn/start.
func (c *conn) Apply(s driver.Settings) <-chan error {
	done := make(chan error, 1)
	if !c.handshaken() {
		c.keep(s)
		done <- nil
		return done
	}
	go func() {
		c.mu.Lock()
		threadModel := c.threadModel
		c.mu.Unlock()
		p := settingsParams(c.threadID, s, threadModel)
		p.SandboxPolicy = c.sandbox(p.SandboxPolicy)
		if _, err := c.peer.Call("thread/settings/update", p); err != nil {
			var rpcErr *rpc.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpc.MethodNotFound {
				c.keep(s)
				done <- nil
				return
			}
			done <- fmt.Errorf("codex thread/settings/update: %w", err)
			return
		}
		c.keep(s)
		done <- nil
	}()
	return done
}

func (c *conn) keep(s driver.Settings) {
	c.mu.Lock()
	c.settings = s
	c.mu.Unlock()
}

func (c *conn) Close() error { return c.p.Close() }

func (c *conn) Answer(prompt *nodev1.Item, option, text string) error {
	c.mu.Lock()
	req, ok := c.pending[prompt.Id]
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("prompt %s: %w", prompt.Id, driver.ErrPromptNotPending)
	}
	res, err := req.reply(prompt.GetPrompt(), option)
	if err != nil {
		return err
	}
	c.mu.Lock()
	delete(c.pending, prompt.Id)
	c.mu.Unlock()
	return c.peer.Reply(req.request, res)
}

func (c *conn) setTurn(id string) {
	c.mu.Lock()
	c.turnID = id
	c.turnActive = id != ""
	c.mu.Unlock()
}

func (c *conn) endTurn() {
	c.mu.Lock()
	c.turnActive = false
	c.mu.Unlock()
}

func (c *conn) emit(ev driver.Event) { c.events <- ev }

func (c *conn) emitItem(it *nodev1.Item) {
	c.emit(driver.Upsert{Item: proto.Clone(it).(*nodev1.Item)})
}

func (c *conn) handle(line []byte) error { return c.peer.Dispatch(line, c) }

// Notification handles what Codex reports about the thread. Subagents run
// in threads of their own, whose turns only tell how their tasks fare.
func (c *conn) Notification(method string, params json.RawMessage) error {
	if c.shared != nil {
		return c.sharedMessage(sharedCodexMessage{method: method, params: params})
	}
	return c.notification(method, params)
}

func (c *conn) notification(method string, params json.RawMessage) error {
	c.dispatchMu.Lock()
	defer c.dispatchMu.Unlock()
	// serverRequest/resolved may belong to a subagent thread's approval request.
	if method == "serverRequest/resolved" {
		var n resolvedNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return nil
		}
		c.resolved(n.RequestID)
		return nil
	}
	var ref threadRef
	json.Unmarshal(params, &ref) // some notifications carry no params
	if ref.ThreadID != "" && c.handshaken() && ref.ThreadID != c.threadID {
		return c.agentNotification(ref.ThreadID, method, params)
	}
	switch method {
	case "turn/started":
		var n turnNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		c.setTurn(n.Turn.ID)
		if (c.spec.TrackNativeTurns || c.endpoint != "") && n.Turn.ID != "" && c.shared == nil {
			c.emit(driver.NativeTurnStarted{ID: n.Turn.ID})
		}
	case "turn/completed":
		var n turnNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		c.endTurn()
		turnUsage := c.finishTurnUsage()
		err := turnErr(n.Turn, c.failure)
		if err != nil && (c.limited || n.Turn.Error.usageLimit()) {
			err = &driver.UsageLimitError{Reset: exhaustedReset(c.limits), Err: err}
		}
		c.emit(driver.TurnEnded{Err: err, Usage: turnUsage})
		c.usage, c.failure, c.limited = tokenUsage{}, "", false
		c.goEmit(c.listTerminals)
	case "item/started", "item/completed":
		var n itemNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		if n.Item.Type == "subAgentActivity" {
			c.subAgentActivity(&n.Item)
			return nil
		}
		if c.endpoint != "" && c.shared == nil && method == "item/started" && n.Item.Type == "userMessage" {
			c.terminalInput(n.Item)
		}
		if it := renderItem(&n.Item, method == "item/completed"); it != nil {
			c.items[it.Id] = it
			c.emitItem(it)
		}
		if method == "item/completed" {
			delete(c.reasoningSummary, n.Item.ID)
			c.settlePendingForTool(n.Item.ID, n.Item.Status != "failed" && n.Item.Status != "declined")
		}
		c.follow(&n.Item, method == "item/completed")
	case "item/agentMessage/delta", "item/plan/delta", "item/reasoning/summaryTextDelta", "item/reasoning/textDelta", "item/commandExecution/outputDelta":
		var n deltaNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		switch method {
		case "item/reasoning/summaryTextDelta":
			if c.reasoningSummary == nil {
				c.reasoningSummary = map[string]bool{}
			}
			c.reasoningSummary[n.ItemID] = true
		case "item/reasoning/textDelta":
			// Match renderItem: prefer concise summary stream whenever summary deltas are active.
			if c.reasoningSummary[n.ItemID] {
				return nil
			}
		case "item/commandExecution/outputDelta":
			c.commandOutput(n.ItemID, n.Delta)
		}
		c.delta(n.ItemID, n.Delta)
	case "item/reasoning/summaryPartAdded":
		var n deltaNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		if c.reasoningSummary == nil {
			c.reasoningSummary = map[string]bool{}
		}
		c.reasoningSummary[n.ItemID] = true
		if n.SummaryIndex > 0 {
			c.delta(n.ItemID, "\n\n")
		}
	case "turn/plan/updated":
		var n planNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		c.emitItem(planItem(&n))
	case "thread/tokenUsage/updated":
		var n tokenUsageNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		last := n.TokenUsage.Last
		total := n.TokenUsage.Total
		c.usage = last
		if total.InputTokens > 0 || total.OutputTokens > 0 || total.TotalTokens > 0 {
			if !c.hasBaseline && c.spec.Resume != "" {
				c.mu.Lock()
				active := c.turnActive
				c.mu.Unlock()
				if !active {
					c.turnBaseline = total
					c.hasBaseline = true
				}
			}
			c.usageTotal = total
			c.hasTotal = true
		}
		used := cmp.Or(last.TotalTokens, last.InputTokens+last.OutputTokens)
		if used > 0 && n.TokenUsage.ModelContextWindow > 0 {
			c.emit(driver.Context{UsedTokens: used, WindowTokens: n.TokenUsage.ModelContextWindow})
		}
	case "thread/settings/updated":
		var n threadSettingsNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		sel := settingsSelection(&n)
		c.syncSettings(sel)
		c.emit(sel)
	case "model/rerouted", "warning", "configWarning", "deprecationNotice":
		var n warningNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		if n.ToModel != "" {
			c.emit(driver.Selection{ResolvedModel: n.ToModel})
		}
		c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, warningText(&n)))
	case "error":
		var n errorNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		// An error Codex gives up on fails the turn, which shows it once.
		if !n.WillRetry {
			c.failure = n.Error.Message
			c.limited = n.Error.usageLimit()
			return nil
		}
		c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, n.Error.Message+l10n.T(" (retrying)")))
	case "skills/changed":
		c.goEmit(c.loadSkills)
	case "account/rateLimits/updated":
		var n rateLimitsNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		if lim := notificationRateLimits(&n.RateLimits, time.Now()); lim != nil {
			c.limits = lim
			c.emit(driver.RateLimits{Limits: lim})
		}
	}
	return nil
}

// finishTurnUsage computes this turn's full token usage across all LLM calls
// in a multi-step turn by taking the delta of cumulative thread totals,
// falling back to the last call when totals were not reported.
func (c *conn) finishTurnUsage() driver.Usage {
	if c.hasTotal {
		in := max(c.usageTotal.InputTokens-c.turnBaseline.InputTokens, 0)
		out := max(c.usageTotal.OutputTokens-c.turnBaseline.OutputTokens, 0)
		cacheRead := max(c.usageTotal.CachedInputTokens-c.turnBaseline.CachedInputTokens, 0)
		cacheWrite := max(c.usageTotal.CacheWriteInputTokens-c.turnBaseline.CacheWriteInputTokens, 0)
		c.turnBaseline = c.usageTotal
		c.hasBaseline = true
		if in > 0 || out > 0 {
			return driver.Usage{
				InputTokens:      in,
				OutputTokens:     out,
				CacheReadTokens:  cacheRead,
				CacheWriteTokens: cacheWrite,
			}
		}
	}
	return driver.Usage{
		InputTokens:      c.usage.InputTokens,
		OutputTokens:     c.usage.OutputTokens,
		CacheReadTokens:  c.usage.CachedInputTokens,
		CacheWriteTokens: c.usage.CacheWriteInputTokens,
	}
}

func (c *conn) syncSettings(sel driver.Selection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sel.Model != "" {
		c.settings.Model = sel.Model
		c.threadModel = sel.Model
	}
	if sel.Mode != "" {
		c.settings.Mode = sel.Mode
	}
	if sel.Plan != nil {
		c.settings.Plan = *sel.Plan
	}
	if len(sel.Options) > 0 {
		if c.settings.Options == nil {
			c.settings.Options = map[string]string{}
		}
		for k, v := range sel.Options {
			c.settings.Options[k] = v
		}
	}
}

// follow updates the tasks an item tells of.
func (c *conn) follow(it *threadItem, completed bool) {
	switch {
	case it.Type == "collabAgentToolCall":
		c.collab(it)
	case it.Type == "commandExecution" && completed:
		c.commandCompleted(it)
	case it.Type == "commandExecution":
		c.commandStarted(it)
	}
}

func (c *conn) agentNotification(threadID, method string, params json.RawMessage) error {
	switch method {
	case "turn/started", "turn/completed":
		var n turnNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		c.agentTurn(threadID, n.Turn.Status)
		return nil
	case "item/started", "item/completed":
		t := c.task(threadID)
		if t == nil || t.Kind != nodev1.TaskKind_TASK_KIND_AGENT || t.ToolItem == "" {
			return nil
		}
		var n itemNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		completed := method == "item/completed"
		if it := renderItem(&n.Item, completed); it != nil {
			it.Id = "sub-" + threadID + "-" + it.Id
			it.ParentToolId = t.ToolItem
			c.items[it.Id] = it
			c.emitItem(it)
			c.noteAgentItem(threadID, it, completed)
		}
		if completed {
			delete(c.reasoningSummary, "sub-"+threadID+"-"+n.Item.ID)
			c.settlePendingForTool(n.Item.ID, n.Item.Status != "failed" && n.Item.Status != "declined")
		}
		return nil
	case "item/agentMessage/delta", "item/plan/delta", "item/reasoning/summaryTextDelta", "item/reasoning/textDelta", "item/commandExecution/outputDelta":
		var n deltaNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		itemID := "sub-" + threadID + "-" + n.ItemID
		switch method {
		case "item/reasoning/summaryTextDelta":
			if c.reasoningSummary == nil {
				c.reasoningSummary = map[string]bool{}
			}
			c.reasoningSummary[itemID] = true
		case "item/reasoning/textDelta":
			if c.reasoningSummary[itemID] {
				return nil
			}
		}
		c.delta(itemID, n.Delta)
		return nil
	case "item/reasoning/summaryPartAdded":
		var n deltaNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		itemID := "sub-" + threadID + "-" + n.ItemID
		if c.reasoningSummary == nil {
			c.reasoningSummary = map[string]bool{}
		}
		c.reasoningSummary[itemID] = true
		if n.SummaryIndex > 0 {
			c.delta(itemID, "\n\n")
		}
		return nil
	case "thread/tokenUsage/updated":
		var n tokenUsageNotification
		if err := json.Unmarshal(params, &n); err != nil {
			return err
		}
		total := n.TokenUsage.Total
		used := cmp.Or(total.TotalTokens, total.InputTokens+total.OutputTokens)
		c.noteAgentUsage(threadID, used)
		return nil
	}
	return nil
}

func (c *conn) delta(itemID, text string) {
	if _, ok := c.items[itemID]; ok {
		c.emit(driver.Delta{Item: itemID, Text: text})
	}
}

func turnErr(t turn, failure string) error {
	switch {
	case t.Status != "failed":
		return nil
	case t.Error != nil:
		return errors.New(t.Error.Message)
	case failure != "":
		return errors.New(failure)
	}
	return errors.New("codex turn failed")
}

func settingsSelection(n *threadSettingsNotification) driver.Selection {
	t := n.ThreadSettings
	plan := t.CollaborationMode.Mode == "plan"
	sel := driver.Selection{
		Model:         t.Model,
		ResolvedModel: t.Model,
		Mode:          modeOf(t.SandboxPolicy.Type, t.ApprovalsReviewer),
		Plan:          &plan,
		Options:       map[string]string{},
	}
	if t.Effort != nil {
		sel.Options[optEffort] = *t.Effort
	}
	if t.ServiceTier != nil {
		sel.Options[optServiceTier] = *t.ServiceTier
	}
	return sel
}

func warningText(n *warningNotification) string {
	if n.ToModel != "" {
		return fmt.Sprintf(l10n.T("Codex switched the model from %s to %s"), n.FromModel, n.ToModel)
	}
	return cmp.Or(n.Message, joinParagraphs(n.Summary, n.Details))
}
