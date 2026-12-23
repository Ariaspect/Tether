// Package claude drives the claude CLI through its stream-json control
// protocol, the same protocol the Claude Agent SDK speaks.
package claude

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/elicitation"
	"github.com/kheesu/tether/server/node/driver/proc"

	"github.com/kheesu/tether/server/internal/l10n"
)

type Driver struct {
	// Bin is the claude executable.
	Bin string

	// overageName caches the first model-scoped display name from get_usage so
	// streamed seven_day_overage_included events map to the same window id.
	overageName atomic.Pointer[string]
}

// New runs command, or claude when it is empty.
func New(command string) *Driver { return &Driver{Bin: cmp.Or(command, "claude")} }

func (d *Driver) Interactive() []string { return []string{d.Bin} }

func (d *Driver) InteractiveResumeArgs(handle string) []string {
	return []string{"--resume", handle}
}

// InteractiveRemote is Claude Code's own interface working on r.
func (d *Driver) InteractiveRemote(r *driver.Remote) []string {
	spec := driver.Spec{Remote: r}
	out := append([]string{d.Bin}, mcpConfigArgs(spec)...)
	return append(out, remoteArgs(spec)...)
}

// Agent leaves models and modes to Probe.
func (d *Driver) Agent(ctx context.Context) *nodev1.Agent {
	agent := &nodev1.Agent{
		Id:           "claude",
		Title:        "Claude Code",
		DefaultModel: "default",
		DefaultMode:  "default",
	}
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
	session := spec.Resume
	if session == "" {
		session = newUUID()
	}
	p, err := proc.StartWithEnv(spec.Cwd, spec.Env, d.Bin, args(spec, session)...)
	if err != nil {
		return nil, err
	}
	c := newConn(p, spec.Settings)
	c.overageName = &d.overageName
	c.resumed = spec.Resume != ""
	if !spec.Fork {
		c.emit(driver.Handle{Value: session})
	}
	if err := c.initialize(); err != nil {
		p.Close()
		return nil, err
	}
	go c.run()
	return c, nil
}

// args is the command line of a conversation; session is its id, new or
// the one spec.Resume continues.
func args(spec driver.Spec, session string) []string {
	s := spec.Settings
	out := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--input-format", "stream-json",
		"--permission-prompt-tool=stdio",
		"--include-partial-messages",
		"--replay-user-messages",
		// -p hides thinking unless a display is asked for.
		"--thinking-display", "summarized",
	}
	if bypassPermissionsAvailable(spec.Env) {
		// Lets the conversation switch to bypassPermissions later.
		out = append(out, "--allow-dangerously-skip-permissions")
	}
	if s.Model != "" {
		out = append(out, "--model", s.Model)
	}
	if effort := s.Options[optEffort]; effort != "" && effort != "default" {
		out = append(out, "--effort", effort)
	}
	if fast, ok := s.Options[optFast]; ok {
		out = append(out, "--settings", fmt.Sprintf(`{"fastMode":%t}`, fast == "true"))
	}
	if pm := permissionMode(s); pm != "" {
		out = append(out, "--permission-mode", pm)
	}
	out = append(out, mcpConfigArgs(spec)...)
	out = append(out, remoteArgs(spec)...)
	if spec.ReadOnly {
		disallowed := "Edit,Write,NotebookEdit"
		if spec.Remote != nil {
			disallowed += "," + remoteTool("Edit") + "," + remoteTool("Write")
		}
		out = append(out, "--disallowedTools", disallowed)
	}
	if thinkingOff(s) {
		out = append(out, "--thinking", "disabled")
	}
	if spec.Resume != "" {
		out = append(out, "--resume", session)
		if spec.Fork {
			out = append(out, "--fork-session")
		}
		return out
	}
	return append(out, "--session-id", session)
}

// permissionMode is the CLI's mode for s: plan is a mode there.
func permissionMode(s driver.Settings) string {
	if s.Plan {
		return "plan"
	}
	return s.Mode
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// process is what a conn needs of proc.Process.
type process interface {
	WriteJSON(v any) error
	ReadLines(fn func(line []byte) error) error
	Wait() error
	Close() error
}

type pendingPermission struct {
	item        *nodev1.Item
	toolUseID   string
	input       json.RawMessage
	suggestions json.RawMessage
	form        *elicitation.Form
}

// streamState tracks streaming block ids for either the root stream ("") or
// one active subagent identified by its parent tool_use id.
type streamState struct {
	msgID  string
	blocks map[int]string      // stream block index → item id
	queued map[string][]string // message id + block type → streamed item ids awaiting the final block
}

type conn struct {
	p           process
	events      chan driver.Event
	err         error
	exited      chan struct{}
	nextID      atomic.Int64
	resumed     bool
	overageName *atomic.Pointer[string]

	mu      sync.Mutex
	pending map[string]pendingPermission
	// Called on the run goroutine with the response to the request of that id.
	waiters map[string]func(*controlResponse)
	// What the CLI runs with as far as this conn knows.
	settings      driver.Settings
	seenUsers     map[string]struct{}
	seenUserOrder []string
	remoteControl *nodev1.ClaudeRemoteControl
	remoteEpoch   *int64
	bridgeDone    chan struct{} // closed on Remote Control teardown or process exit

	// Turn and background subagent state (guarded by mu).
	turnActive      bool
	turnGen         uint64
	waitingBg       bool
	interrupting    bool
	pendingUsage    driver.Usage
	pendingErr      error
	runningBgAgents map[string]bool
	stoppingTasks   map[string]bool
	// limited is set once a rate_limit_event of this turn said "rejected";
	// limitReset is the latest reset those events gave.
	limited    bool
	limitReset time.Time

	// Send holds messages until the CLI is set up, so the first turn runs
	// with the settings.
	sendMu sync.Mutex
	ready  bool
	held   []driver.Input

	// Owned by the run goroutine.
	streams         map[string]*streamState // "" for root; parent_tool_use_id for subagents
	tools           map[string]*nodev1.Item
	tasks           map[string]*nodev1.Task
	cost            float64 // the CLI's running total of the conversation's cost
	costInitialized bool
	fastWarning     string // the fast mode warning shown last
}

func newConn(p process, s driver.Settings) *conn {
	return &conn{
		p:               p,
		events:          make(chan driver.Event, 256),
		exited:          make(chan struct{}),
		pending:         make(map[string]pendingPermission),
		waiters:         make(map[string]func(*controlResponse)),
		settings:        s,
		seenUsers:       make(map[string]struct{}),
		runningBgAgents: make(map[string]bool),
		stoppingTasks:   make(map[string]bool),
		streams:         make(map[string]*streamState),
		tools:           make(map[string]*nodev1.Item),
		tasks:           make(map[string]*nodev1.Task),
	}
}

func (c *conn) streamOf(parent string) *streamState {
	st, ok := c.streams[parent]
	if !ok {
		st = &streamState{
			blocks: make(map[int]string),
			queued: make(map[string][]string),
		}
		c.streams[parent] = st
	}
	return st
}

func (c *conn) Events() <-chan driver.Event { return c.events }
func (c *conn) Err() error                  { return c.err }

func (c *conn) run() {
	readErr := c.p.ReadLines(c.handle)
	if readErr != nil {
		c.p.Close()
	}
	c.err = errors.Join(readErr, c.p.Wait())
	c.updateBridge(nil)
	close(c.exited)
	close(c.events)
}

// maxClaudeImageBytes matches Anthropic Messages API's 5 MiB per-image limit.
const maxClaudeImageBytes = 5 << 20

var claudeImageTypes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/gif":  true,
	"image/webp": true,
}

func (c *conn) beginTurn() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.beginTurnLocked()
}

func (c *conn) beginTurnLocked() uint64 {
	c.turnActive = true
	c.turnGen++
	c.waitingBg = false
	c.interrupting = false
	c.pendingUsage = driver.Usage{}
	c.pendingErr = nil
	c.limited, c.limitReset = false, time.Time{}
	return c.turnGen
}

func (c *conn) clearWaitingBg() {
	c.mu.Lock()
	c.waitingBg = false
	c.mu.Unlock()
}

func (c *conn) stopRunningBgAgents() {
	c.mu.Lock()
	bgIDs := make([]string, 0, len(c.runningBgAgents))
	for id := range c.runningBgAgents {
		bgIDs = append(bgIDs, id)
		c.stoppingTasks[id] = true
	}
	c.mu.Unlock()
	for _, id := range bgIDs {
		_ = c.control(map[string]any{"subtype": "stop_task", "task_id": id}, nil)
	}
}

// finishTurn emits TurnEnded at most once for gen; must run on c.run().
func (c *conn) finishTurn(gen uint64) {
	c.mu.Lock()
	if !c.turnActive || c.turnGen != gen {
		c.mu.Unlock()
		return
	}
	usage := c.pendingUsage
	err := c.pendingErr
	c.turnActive = false
	c.waitingBg = false
	c.interrupting = false
	c.pendingUsage = driver.Usage{}
	c.pendingErr = nil
	c.mu.Unlock()

	c.emit(driver.TurnEnded{Err: err, Usage: usage})
	c.askContext()
}

func (c *conn) Send(in driver.Input) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	gen := c.beginTurn()
	if !c.ready {
		c.held = append(c.held, in)
		return nil
	}
	if err := c.sendWithPriority(in, ""); err != nil {
		c.mu.Lock()
		if c.turnGen == gen {
			c.turnActive = false
		}
		c.mu.Unlock()
		return err
	}
	return nil
}

// Steer injects a mid-turn follow-up message with priority="now" into Claude's
// stream-json stdin so it is processed without canceling the active turn.
func (c *conn) Steer(in driver.Input) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if !c.ready {
		return errors.New("claude is still initializing")
	}
	c.clearWaitingBg()
	return c.sendWithPriority(in, "now")
}

func (c *conn) send(in driver.Input) error { return c.sendWithPriority(in, "") }

// rememberUser bounds the replay cache shared by Tether and bridge prompts.
func (c *conn) rememberUser(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.seenUsers[id]; ok {
		return false
	}
	c.seenUsers[id] = struct{}{}
	c.seenUserOrder = append(c.seenUserOrder, id)
	if len(c.seenUserOrder) > 128 {
		delete(c.seenUsers, c.seenUserOrder[0])
		c.seenUserOrder = c.seenUserOrder[1:]
	}
	return true
}

func (c *conn) sendWithPriority(in driver.Input, priority string) error {
	var content any = in.Text
	if len(in.Attachments) > 0 {
		var blocks []any
		var pathOnly []driver.Attachment
		for _, a := range in.Attachments {
			if mime, data, ok := driver.ReadImageBase64Limit(a, claudeImageTypes, maxClaudeImageBytes); ok {
				blocks = append(blocks, imageContentBlock{
					Type:   "image",
					Source: imageSource{Type: "base64", MediaType: mime, Data: data},
				})
			} else {
				pathOnly = append(pathOnly, a)
			}
		}
		// Claude reads the trailing text block for slash commands, so text goes last.
		if text := driver.TextWithFiles(in.Text, pathOnly); text != "" {
			blocks = append(blocks, textContentBlock{Type: "text", Text: text})
		}
		content = blocks
	}
	id := newUUID()
	c.rememberUser(id)
	err := c.p.WriteJSON(userInput{
		Type:     "user",
		UUID:     id,
		Message:  userMessage{Role: "user", Content: content},
		Priority: priority,
	})
	if err != nil {
		c.mu.Lock()
		delete(c.seenUsers, id)
		c.mu.Unlock()
	}
	return err
}

// release sends the messages Send held; it runs once the CLI is set up.
func (c *conn) release() {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.ready = true
	for _, in := range c.held {
		c.send(in)
	}
	c.held = nil
}

func (c *conn) Interrupt() error {
	c.mu.Lock()
	c.interrupting = true
	gen := c.turnGen
	bgIDs := make([]string, 0, len(c.runningBgAgents))
	for id := range c.runningBgAgents {
		bgIDs = append(bgIDs, id)
		c.stoppingTasks[id] = true
	}
	c.mu.Unlock()

	for _, id := range bgIDs {
		_ = c.control(map[string]any{"subtype": "stop_task", "task_id": id}, nil)
	}
	return c.control(map[string]any{"subtype": "interrupt"}, func(r *controlResponse) {
		c.report(r)
		c.mu.Lock()
		shouldFinish := c.turnActive && c.waitingBg && c.turnGen == gen
		c.mu.Unlock()
		if shouldFinish {
			c.finishTurn(gen)
		}
	})
}

func (c *conn) Close() error { return c.p.Close() }

func (c *conn) Answer(prompt *nodev1.Item, option, text string) error {
	requestID := strings.TrimPrefix(prompt.Id, "perm-")
	c.mu.Lock()
	perm, ok := c.pending[requestID]
	delete(c.pending, requestID)
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("prompt %s: %w", prompt.Id, driver.ErrPromptNotPending)
	}
	if perm.form != nil {
		res, err := perm.form.Reply(prompt.GetPrompt(), option)
		if err != nil {
			c.mu.Lock()
			c.pending[requestID] = perm
			c.mu.Unlock()
			return err
		}
		return c.respond(requestID, res)
	}
	var decision any
	switch option {
	case optionAllow:
		input := perm.input
		if questions := prompt.GetPrompt().GetQuestions(); len(questions) > 0 {
			var err error
			if input, err = withAnswers(input, questions); err != nil {
				c.mu.Lock()
				c.pending[requestID] = perm
				c.mu.Unlock()
				return err
			}
		}
		decision = permissionAllow{Behavior: "allow", UpdatedInput: input, ToolUseID: perm.toolUseID}
	case optionAllowAlways:
		decision = permissionAllow{
			Behavior:           "allow",
			UpdatedInput:       perm.input,
			UpdatedPermissions: scopeSuggestionsToSession(perm.suggestions),
			ToolUseID:          perm.toolUseID,
		}
	case optionDeny:
		decision = permissionDeny{Behavior: "deny", Message: firstNonEmpty(text, l10n.T("The user denied this action")), ToolUseID: perm.toolUseID}
	default:
		c.mu.Lock()
		c.pending[requestID] = perm
		c.mu.Unlock()
		return fmt.Errorf("unknown option %q", option)
	}
	return c.respond(requestID, decision)
}

// scopeSuggestionsToSession rewrites destination on every permission suggestion
// to "session" so "本会话内总是允许" never persists rules to user/project disk settings.
func scopeSuggestionsToSession(raw json.RawMessage) json.RawMessage {
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
		return raw
	}
	for _, entry := range list {
		if entry != nil {
			entry["destination"] = "session"
		}
	}
	out, err := json.Marshal(list)
	if err != nil {
		return raw
	}
	return out
}

// control sends a control request. then, when not nil, gets its response.
func (c *conn) control(request any, then func(*controlResponse)) error {
	id := fmt.Sprintf("tether-%d", c.nextID.Add(1))
	if then != nil {
		c.mu.Lock()
		c.waiters[id] = then
		c.mu.Unlock()
	}
	if err := c.p.WriteJSON(outgoingControlRequest{Type: "control_request", RequestID: id, Request: request}); err != nil {
		if then != nil {
			c.mu.Lock()
			delete(c.waiters, id)
			c.mu.Unlock()
		}
		return err
	}
	return nil
}

// call sends a control request and waits for its response. then, when not
// nil, gets a successful response on the run goroutine before call returns.
func (c *conn) call(request any, then func(json.RawMessage)) error {
	done := make(chan error, 1)
	err := c.control(request, func(r *controlResponse) {
		if r.Subtype == "error" {
			done <- errors.New(r.Error)
			return
		}
		if then != nil {
			then(r.Response)
		}
		done <- nil
	})
	if err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-c.exited:
		return errors.New(l10n.T("claude exited"))
	}
}

// report shows why the CLI refused a request nobody waits for.
func (c *conn) report(r *controlResponse) {
	if r.Subtype == "error" {
		c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_ERROR, r.Error))
	}
}

func (c *conn) respond(requestID string, response any) error {
	return c.p.WriteJSON(outgoingControlResponse{
		Type:     "control_response",
		Response: controlSuccess{Subtype: "success", RequestID: requestID, Response: response},
	})
}

func (c *conn) emit(ev driver.Event) { c.events <- ev }

// emitItem hands the run goroutine's item to the session as a copy, since
// the driver keeps updating its own.
func (c *conn) emitItem(it *nodev1.Item) {
	c.emit(driver.Upsert{Item: proto.Clone(it).(*nodev1.Item)})
}

func (c *conn) handle(line []byte) error {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		return fmt.Errorf("claude wrote invalid JSON: %w", err)
	}
	switch m.Type {
	case "system":
		c.system(&m, line)
	case "stream_event":
		if parent, ok := c.streamParent(m.ParentToolUseID); ok {
			if parent == "" {
				c.clearWaitingBg()
			}
			c.streamEvent(parent, m.streamEvent())
		}
	case "assistant":
		// An API error's text is the result's error too.
		if !m.IsAPIErrorMessage {
			if parent, ok := c.streamParent(m.ParentToolUseID); ok {
				if parent == "" {
					c.clearWaitingBg()
				}
				c.assistant(parent, m.api())
			}
		}
	case "user":
		c.remoteUser(&m)
		c.toolResults(m.api())
	case "result":
		if m.ParentToolUseID == nil {
			c.result(&m)
		}
	case "control_request":
		return c.controlRequest(m.RequestID, m.Request)
	case "control_cancel_request":
		c.cancelRequest(m.RequestID)
	case "rate_limit_event":
		c.noteRejection(m.RateLimitInfo)
		if lim := c.rateLimitEvent(m.RateLimitInfo); lim != nil {
			c.emit(driver.RateLimits{Limits: lim})
		}
	case "control_response":
		if m.Response == nil {
			return nil
		}
		c.mu.Lock()
		then, ok := c.waiters[m.Response.RequestID]
		delete(c.waiters, m.Response.RequestID)
		c.mu.Unlock()
		if ok {
			then(m.Response)
		}
	}
	return nil
}

func (c *conn) system(m *message, line []byte) {
	switch m.Subtype {
	case "bridge_state":
		c.bridgeState(m)
	case "init":
		c.emit(driver.Handle{Value: m.SessionID})
		if m.PermissionMode != "" {
			c.permissionModeIs(m.PermissionMode, m.Model)
		} else if m.Model != "" {
			c.emit(driver.Selection{ResolvedModel: m.Model})
		}
		c.checkFast(m.FastModeState, m.FastModeDisabledReason)
	case "status":
		if m.PermissionMode != "" {
			c.permissionModeIs(m.PermissionMode, "")
		}
		c.checkFast(m.FastModeState, m.FastModeDisabledReason)
	case "compact_boundary":
		c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_INFO, l10n.T("Context compacted")))
		c.askContext()
	case "local_command_output":
		var out localCommandOutput
		json.Unmarshal(line, &out)
		c.emitItem(textItem("local-"+ids.New(), "text", out.Content, false))
	case "commands_changed":
		var changed commandsChanged
		json.Unmarshal(line, &changed)
		c.emit(driver.Commands{List: slashCommands(changed.Commands)})
	case "task_started", "task_progress", "task_updated", "task_notification":
		var ev taskEvent
		json.Unmarshal(line, &ev)
		c.task(m.Subtype, &ev)
	case "background_tasks_changed":
		var set backgroundTasks
		json.Unmarshal(line, &set)
		c.backgroundTasks(&set)
	case "api_retry":
		var r apiRetry
		json.Unmarshal(line, &r)
		c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING,
			fmt.Sprintf(l10n.T("API request failed (%s); retrying %d/%d"), r.Error, r.Attempt, r.MaxRetries)))
	case "informational":
		var info informational
		json.Unmarshal(line, &info)
		level := nodev1.NoticeLevel_NOTICE_LEVEL_INFO
		if info.Level == "warning" {
			level = nodev1.NoticeLevel_NOTICE_LEVEL_WARNING
		}
		c.emitItem(notice(level, info.Content))
	case "permission_denied":
		var denied permissionDenied
		json.Unmarshal(line, &denied)
		it := c.tools[denied.ToolUseID]
		if call := it.GetTool(); call != nil {
			call.Status = nodev1.ToolStatus_TOOL_STATUS_FAILED
			call.Output = firstNonEmpty(denied.DecisionReason, denied.Message)
			c.emitItem(it)
		}
		c.settlePendingForTool(denied.ToolUseID, false)
	}
}

// permissionModeIs reports the mode the CLI says it runs in, and the model
// when it tells.
func (c *conn) permissionModeIs(mode, resolvedModel string) {
	if mode == "manual" {
		mode = "default"
	}
	plan := mode == "plan"
	sel := driver.Selection{ResolvedModel: resolvedModel, Plan: &plan}
	c.mu.Lock()
	c.settings.Plan = plan
	if !plan {
		sel.Mode = mode
		c.settings.Mode = mode
	}
	c.mu.Unlock()
	c.emit(sel)
}

// checkFast warns once per reason when fast mode is asked for but off.
func (c *conn) checkFast(state, reason string) {
	warning := ""
	if c.current().Options[optFast] == "true" && state != "" && state != "on" {
		warning = l10n.T("Fast mode didn't apply:") + firstNonEmpty(reason, state)
	}
	if warning != "" && warning != c.fastWarning {
		c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, warning))
	}
	c.fastWarning = warning
}

func (c *conn) result(m *message) {
	c.mu.Lock()
	active := c.turnActive
	gen := c.turnGen
	c.mu.Unlock()

	if !active {
		if c.costInitialized && m.TotalCostUSD > c.cost {
			c.cost = m.TotalCostUSD
		}
		return
	}

	if root, ok := c.streams[""]; ok {
		clear(root.queued)
	}
	var err error
	if m.IsError {
		err = errors.New(firstNonEmpty(strings.Join(m.Errors, "\n"), m.Result, m.Subtype))
	}
	// total_cost_usd is the conversation's so far, the turn's is the growth.
	// On a resumed conversation, the first result carries the historical total,
	// so seed c.cost as baseline rather than billing historical spend to turn 1.
	var cost float64
	if m.TotalCostUSD > 0 {
		if c.resumed && !c.costInitialized {
			c.cost = m.TotalCostUSD
		} else {
			cost = max(m.TotalCostUSD-c.cost, 0)
			c.cost = m.TotalCostUSD
		}
		c.costInitialized = true
	}
	u := m.Usage
	inTok := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	outTok := u.OutputTokens
	cacheRead := u.CacheReadInputTokens
	cacheWrite := u.CacheCreationInputTokens
	if inTok == 0 && outTok == 0 && len(m.ModelUsage) > 0 {
		for _, mu := range m.ModelUsage {
			inTok += mu.InputTokens + mu.CacheCreationInputTokens + mu.CacheReadInputTokens
			outTok += mu.OutputTokens
			cacheRead += mu.CacheReadInputTokens
			cacheWrite += mu.CacheCreationInputTokens
		}
	}

	c.mu.Lock()
	c.pendingUsage.InputTokens += inTok
	c.pendingUsage.OutputTokens += outTok
	c.pendingUsage.CacheReadTokens += cacheRead
	c.pendingUsage.CacheWriteTokens += cacheWrite
	c.pendingUsage.CostUSD += cost
	c.pendingUsage.GenerationDuration += time.Duration(m.DurationAPIMs) * time.Millisecond
	if err != nil && c.limited {
		err = &driver.UsageLimitError{Reset: c.limitReset, Err: err}
	}
	if err != nil && c.pendingErr == nil {
		c.pendingErr = err
	}
	forceEnd := m.IsError || c.interrupting
	hasBg := len(c.runningBgAgents) > 0
	if !forceEnd && hasBg {
		c.waitingBg = true
		c.mu.Unlock()
		c.askContext()
		return
	}
	c.mu.Unlock()

	if forceEnd && hasBg {
		c.stopRunningBgAgents()
	}
	c.finishTurn(gen)
}

func (c *conn) streamParent(parent *string) (string, bool) {
	if parent == nil || *parent == "" {
		return "", true
	}
	pid := *parent
	if _, ok := c.tools[pid]; ok {
		return pid, true
	}
	return "", false
}

func (c *conn) streamEvent(parent string, ev *streamEvent) {
	if ev == nil {
		return
	}
	st := c.streamOf(parent)
	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			st.msgID = ev.Message.ID
		}
		clear(st.blocks)
	case "content_block_start":
		if ev.ContentBlock == nil {
			return
		}
		kind := ev.ContentBlock.Type
		if kind != "text" && kind != "thinking" {
			return
		}
		id := fmt.Sprintf("%s-%d", st.msgID, ev.Index)
		if parent != "" {
			id = fmt.Sprintf("sub-%s-%s-%d", parent, st.msgID, ev.Index)
		}
		st.blocks[ev.Index] = id
		key := st.msgID + "/" + kind
		st.queued[key] = append(st.queued[key], id)
		it := textItem(id, kind, "", true)
		it.ParentToolId = parent
		c.emitItem(it)
	case "content_block_delta":
		if ev.Delta == nil {
			return
		}
		id, ok := st.blocks[ev.Index]
		if !ok {
			return
		}
		switch ev.Delta.Type {
		case "text_delta":
			c.emit(driver.Delta{Item: id, Text: ev.Delta.Text})
		case "thinking_delta":
			c.emit(driver.Delta{Item: id, Text: ev.Delta.Thinking})
		}
	}
}

func (c *conn) assistant(parent string, msg *apiMessage) {
	for i, b := range msg.blocks() {
		switch b.Type {
		case "text":
			it := textItem(c.blockID(parent, msg.ID, b.Type, i), b.Type, b.Text, false)
			it.ParentToolId = parent
			c.emitItem(it)
		case "thinking":
			it := textItem(c.blockID(parent, msg.ID, b.Type, i), b.Type, b.Thinking, false)
			it.ParentToolId = parent
			c.emitItem(it)
		case "tool_use":
			// Subagent internal TodoWrite must not overwrite the root session's todo list.
			if parent != "" && b.Name == "TodoWrite" {
				continue
			}
			it := toolItem(b.ID, b.Name, b.Input)
			it.ParentToolId = parent
			c.tools[b.ID] = it
			c.emitItem(it)
			if parent != "" {
				c.noteSubagentTool(parent, it.GetTool())
			}
		}
	}
}

// noteSubagentTool keeps the parent TOOL_KIND_TASK item's live progress and tool
// counter fresh as soon as a child tool_use arrives, even between task_progress frames.
func (c *conn) noteSubagentTool(parentID string, child *nodev1.ToolCall) {
	if child == nil {
		return
	}
	pit, ok := c.tools[parentID]
	if !ok {
		return
	}
	pcall := pit.GetTool()
	if pcall == nil || pcall.Kind != nodev1.ToolKind_TOOL_KIND_TASK {
		return
	}
	sub := ensureSubagent(pcall)
	sub.ToolUses++
	if label := firstNonEmpty(child.Title, child.Name); label != "" {
		sub.Progress = child.Name + ": " + truncateRunes(label, 80)
	}
	c.emitItem(pit)
}

// blockID is the id of the item a finished block belongs to: the item its
// stream created, or a new one when it was not streamed.
func (c *conn) blockID(parent, msgID, kind string, index int) string {
	st := c.streamOf(parent)
	key := msgID + "/" + kind
	if q := st.queued[key]; len(q) > 0 {
		st.queued[key] = q[1:]
		return q[0]
	}
	if parent != "" {
		return fmt.Sprintf("sub-%s-%s-final-%d", parent, msgID, index)
	}
	return fmt.Sprintf("%s-final-%d", msgID, index)
}

func (c *conn) toolResults(msg *apiMessage) {
	for _, b := range msg.blocks() {
		if b.Type != "tool_result" {
			continue
		}
		if it, ok := c.tools[b.ToolUseID]; ok {
			if call := it.GetTool(); call != nil {
				call.Output = b.resultText()
				call.Status = nodev1.ToolStatus_TOOL_STATUS_COMPLETED
				if b.IsError {
					call.Status = nodev1.ToolStatus_TOOL_STATUS_FAILED
				}
				c.emitItem(it)
			}
		}
		c.settlePendingForTool(b.ToolUseID, !b.IsError)
	}
}

func (c *conn) controlRequest(id string, raw json.RawMessage) error {
	var req controlRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return c.p.WriteJSON(outgoingControlResponse{
			Type:     "control_response",
			Response: controlError{Subtype: "error", RequestID: id, Error: "invalid control_request: " + err.Error()},
		})
	}
	switch req.Subtype {
	case "can_use_tool":
		if c.autoAllowed(req.ToolName) {
			return c.respond(id, permissionAllow{Behavior: "allow", UpdatedInput: req.Input, ToolUseID: req.ToolUseID})
		}
		it := permissionPrompt(id, &req)
		c.mu.Lock()
		c.pending[id] = pendingPermission{item: it, toolUseID: req.ToolUseID, input: req.Input, suggestions: req.Suggestions}
		c.mu.Unlock()
		c.emitItem(it)
		return nil
	case "elicitation":
		form, err := elicitation.Parse(raw, l10n.T("Claude has a question"))
		if err != nil {
			return c.respond(id, elicitation.Cancel())
		}
		it := promptItem(id, form.Prompt)
		c.mu.Lock()
		c.pending[id] = pendingPermission{item: it, form: form}
		c.mu.Unlock()
		c.emitItem(it)
		return nil
	case "request_user_dialog":
		return c.respond(id, map[string]any{"behavior": "cancelled"})
	case "remote_tool_call", "remote_plumbing_call", "remote_tools_probe", "remote_tools_reannounce":
		return nil
	default:
		return c.p.WriteJSON(outgoingControlResponse{
			Type:     "control_response",
			Response: controlError{Subtype: "error", RequestID: id, Error: "Tether does not handle " + req.Subtype},
		})
	}
}

func (c *conn) cancelRequest(id string) {
	c.mu.Lock()
	perm, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if !ok {
		return
	}
	cp := proto.Clone(perm.item).(*nodev1.Item)
	if p := cp.GetPrompt(); p != nil {
		p.State = nodev1.PromptState_PROMPT_STATE_CANCELED
	}
	c.emitItem(cp)
}

// settlePendingForTool retires any still-pending prompt bound to toolUseID once
// Claude reports that the tool has already produced a result or been denied,
// preventing stale approval cards from remaining on the UI.
func (c *conn) settlePendingForTool(toolUseID string, succeeded bool) {
	if toolUseID == "" {
		return
	}
	var settled []*nodev1.Item
	c.mu.Lock()
	for id, perm := range c.pending {
		if perm.toolUseID != toolUseID {
			continue
		}
		delete(c.pending, id)
		cp := proto.Clone(perm.item).(*nodev1.Item)
		if p := cp.GetPrompt(); p != nil {
			if succeeded && p.Kind == nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL {
				p.State = nodev1.PromptState_PROMPT_STATE_ANSWERED
				p.AnswerOption = optionAllow
			} else {
				p.State = nodev1.PromptState_PROMPT_STATE_CANCELED
			}
		}
		settled = append(settled, cp)
	}
	c.mu.Unlock()
	for _, it := range settled {
		c.emitItem(it)
	}
}

func textItem(id, kind, text string, streaming bool) *nodev1.Item {
	if kind == "thinking" {
		return &nodev1.Item{Id: id, Body: &nodev1.Item_Reasoning{Reasoning: &nodev1.Reasoning{Text: text, Streaming: streaming}}}
	}
	return &nodev1.Item{Id: id, Body: &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: text, Streaming: streaming}}}
}

func notice(level nodev1.NoticeLevel, text string) *nodev1.Item {
	return &nodev1.Item{
		Id:   "notice-" + ids.New(),
		Body: &nodev1.Item_Notice{Notice: &nodev1.Notice{Level: level, Text: text}},
	}
}
