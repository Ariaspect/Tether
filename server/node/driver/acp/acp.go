// Package acp drives any agent that speaks the Agent Client Protocol over
// stdio: Antigravity (agy acp), OpenCode, Copilot and others.
package acp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/version"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/diff"
	"github.com/kheesu/tether/server/node/driver/elicitation"
	"github.com/kheesu/tether/server/node/driver/proc"
	"github.com/kheesu/tether/server/node/driver/rpc"
	"github.com/kheesu/tether/server/node/target/tools"

	"github.com/kheesu/tether/server/internal/l10n"
)

// Agent is how to launch one ACP agent.
type Agent struct {
	ID       string
	Title    string
	Command  string
	Args     []string
	Env      []string // extra KEY=VALUE or -KEY (scrub) entries for live sessions & probes
	ProbeEnv []string // extra KEY=VALUE entries used only during background probes
}

// Agents are the ACP agents a node offers when their CLI is installed.
var Agents = []Agent{
	{
		ID:      "antigravity",
		Title:   "Antigravity",
		Command: "agy",
		Args:    []string{"acp"},
		Env:     []string{"AGY_CLI_DISABLE_AUTO_UPDATE=true"},
	},
	{
		ID:      "opencode",
		Title:   "OpenCode",
		Command: "opencode",
		Args:    []string{"acp"},
		Env:     []string{"OPENCODE_CLIENT=acp", "OPENCODE_ENABLE_QUESTION_TOOL=false"},
	},
	{
		ID:      "copilot",
		Title:   "GitHub Copilot",
		Command: "copilot",
		Args:    []string{"--acp"},
		Env:     []string{"-COPILOT_ALLOW_ALL"},
	},
}

type Driver struct {
	agent Agent
	// probeDir is where Probe opens its session. It lasts, as agents that
	// keep a project per directory (OpenCode) keep the probe's.
	probeDir string
}

// New runs command instead of a.Command when it is not empty.
func New(a Agent, probeDir, command string) driver.Driver {
	a.Command = cmp.Or(command, a.Command)
	d := &Driver{agent: a, probeDir: probeDir}
	if a.ID == "antigravity" {
		return &antigravityDriver{d}
	}
	return d
}

// Agent reports the CLI's version. Probe learns what it offers, and a
// conversation reports changes to that as driver.Catalog.
func (d *Driver) Agent(ctx context.Context) *nodev1.Agent {
	agent := &nodev1.Agent{Id: d.agent.ID, Title: d.agent.Title}
	path, err := exec.LookPath(d.agent.Command)
	if err == nil {
		agent.Path = filepath.ToSlash(path)
		agent.Version, err = proc.Version(ctx, path)
	}
	if err != nil {
		agent.UnavailableReason = proc.Unavailable(d.agent.Command, err)
	}
	driver.CheckRemote(agent)
	return agent
}

func (d *Driver) Interactive() []string { return []string{d.agent.Command} }

func (d *Driver) InteractiveResumeArgs(handle string) []string {
	switch d.agent.ID {
	case "opencode":
		return []string{"--session", handle}
	case "antigravity", "copilot":
		return []string{"--resume", handle}
	default:
		return nil
	}
}

func (d *Driver) Start(ctx context.Context, spec driver.Spec) (driver.Conn, error) {
	if spec.Remote == nil && d.agent.ID == "opencode" && spec.InteractiveServer {
		return d.startOpenCode(ctx, spec)
	}
	if spec.Remote != nil {
		if err := driver.ValidateRemote(d.Agent(ctx), spec.Remote); err != nil {
			return nil, err
		}
		spec.ExtraMCPServers = nil
	}
	if spec.Remote != nil && d.agent.ID == "antigravity" {
		if err := writeAgyRemoteAgent(spec.Cwd, spec.Remote, spec.ExtraMCPServers); err != nil {
			return nil, err
		}
	}
	env := append(append([]string(nil), d.agent.Env...), spec.Env...)
	cliPath := envValue(spec.Env, "TETHER_CLI")
	socketPath := envValue(spec.Env, "TETHER_SOCKET")
	extraDirs := orchExtraDirs(cliPath, socketPath, spec.Cwd)
	skipPermissions := d.agent.ID == "antigravity" && spec.Settings.Mode == antigravitySkipPermissionsMode
	launchArgs := buildLaunchArgs(d.agent, extraDirs, skipPermissions)
	if spec.Remote != nil {
		switch d.agent.ID {
		case "antigravity":
			extraDirs = nil
			skipPermissions = false
			launchArgs = append(buildLaunchArgs(d.agent, nil, false), "--agent", agyRemoteAgent)
		case "copilot":
			names := []string{}
			for _, tool := range tools.Names {
				names = append(names, "target-"+tool)
			}
			launchArgs = append(launchArgs, "--disable-builtin-mcps", "--available-tools")
			launchArgs = append(launchArgs, names...)
		case "opencode":
			env = append(env, "-OPENCODE_CONFIG", "-OPENCODE_PERMISSION", "OPENCODE_DISABLE_PROJECT_CONFIG=true", `OPENCODE_CONFIG_CONTENT={"permission":{"*":"deny","target_*":"ask","target_Read":"allow","target_Glob":"allow","target_Grep":"allow","target_BashOutput":"allow"}}`)
		}
	}

	p, err := proc.StartWithEnv(spec.Cwd, env, d.agent.Command, launchArgs...)
	if err != nil {
		return nil, err
	}
	c := newConn(p, p.Exited(), spec)
	c.agentID = d.agent.ID
	c.agentTitle = d.agent.Title
	c.skipPermissions = skipPermissions
	c.extraDirs = extraDirs
	c.p = p
	go c.run()
	c.goEmit(c.handshake)
	return c, nil
}

func buildLaunchArgs(a Agent, extraDirs []string, skipPermissions bool) []string {
	args := append([]string(nil), a.Args...)
	if a.ID == "antigravity" {
		if skipPermissions {
			args = append(args, "--dangerously-skip-permissions")
		}
		for _, dir := range extraDirs {
			args = append(args, "--add-dir", dir)
		}
	}
	return args
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], prefix); ok {
			return v
		}
	}
	return ""
}

// orchExtraDirs returns the narrow runtime directories containing TETHER_CLI
// and TETHER_SOCKET so sandboxed ACP agents (such as agy) can invoke
// "$TETHER_CLI" on the first attempt without failing and retrying outside the
// sandbox. Standard system directories, /, $HOME, and ancestors of cwd are
// never added.
func orchExtraDirs(cliPath, socketPath, cwd string) []string {
	home, _ := os.UserHomeDir()
	cleanHome := filepath.Clean(home)
	cleanCwd := filepath.Clean(cwd)
	systemDirs := map[string]bool{
		"/": true, "/bin": true, "/sbin": true, "/usr": true,
		"/usr/bin": true, "/usr/sbin": true, "/usr/local": true,
		"/usr/local/bin": true, "/usr/local/sbin": true,
		"/opt/homebrew/bin": true, "/tmp": true, "/var": true,
	}
	seen := make(map[string]bool)
	var dirs []string
	for _, p := range []string{cliPath, socketPath} {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		dir := filepath.Clean(filepath.Dir(p))
		if dir == "" || dir == "." || seen[dir] || systemDirs[dir] {
			continue
		}
		if home != "" && dir == cleanHome {
			continue
		}
		if cwd != "" && (dir == cleanCwd || strings.HasPrefix(cleanCwd, dir+string(filepath.Separator))) {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	return dirs
}

const antigravityDelegationPrompt = `This session runs inside Tether.
When delegating or inspecting child sessions, invoke "$TETHER_CLI" with the inherited TETHER_CLI, TETHER_SOCKET, TETHER_SESSION, and TETHER_SESSION_TOKEN environment variables (the CLI binary and runtime socket directories are mounted into the session sandbox, so run "$TETHER_CLI" directly inside the sandbox without BypassSandbox unless it fails). Never print TETHER_SESSION_TOKEN.`

func antigravitySupportsSystemPromptAppend(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var meta struct {
		Antigravity *struct {
			SystemPrompt *struct {
				Append bool `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	}
	return json.Unmarshal(raw, &meta) == nil && meta.Antigravity != nil && meta.Antigravity.SystemPrompt != nil && meta.Antigravity.SystemPrompt.Append
}

// handshakeTimeout bounds opening the session; an agent stuck there would
// keep the conversation running forever.
const handshakeTimeout = 60 * time.Second

type pendingRequest struct {
	id          json.RawMessage
	toolCallID  string
	ruleKey     string
	allowOnceID string
	item        *nodev1.Item
	reply       func(prompt *nodev1.Prompt, option string) (any, error)
	cancel      func() any
}

type conn struct {
	connID          string
	agentID         string
	agentTitle      string
	skipPermissions bool
	cliPath         string
	extraDirs       []string
	p               *proc.Process
	peer            *rpc.Peer
	spec            driver.Spec
	events          chan driver.Event
	err             error

	// emitters counts the goroutines besides run that may emit; run closes
	// events only after they are done.
	emitters        sync.WaitGroup
	emitMu          sync.Mutex
	emitDone        bool
	ready           chan struct{}
	readyErr        error
	failed          atomic.Pointer[error]
	subagentCtx     context.Context
	cancelSubagents context.CancelFunc
	agyHome         string // empty uses ~/.gemini/antigravity-cli; overridable in tests
	// loading is set while session/load replays history the session already has.
	loading atomic.Bool
	// replay is set for a conn that reads a conversation back (see Read):
	// what the user said is part of the replay then, and items the agent
	// does not name are named by their place in it.
	replay          bool
	replayed        atomic.Int64
	sessionID       string             // written before ready is closed
	promptCaps      promptCapabilities // written before ready is closed
	hasSessionClose bool               // written before ready is closed
	resumed         bool               // written before ready is closed

	mu                    sync.Mutex
	pending               map[string]pendingRequest // prompt item id → pending request
	sessionAllows         map[string]bool           // driver-level session allow rules (when agent lacks allow_always)
	stream                *stream
	supportsChildSessions bool
	activeTaskToolID      string
	childSessionTool      map[string]string
	childStreams          map[string]*stream
	subagentTasks         map[string]*nodev1.Task
	watchedAgySubagents   map[string]bool
	subagentParentTools   map[string]*nodev1.Item
	// What the conversation runs with, as the agent last told.
	modelConfig     string // id of the config option choosing the model, if the agent has one
	modeConfig      string // id of the config option choosing the mode, if the agent has one
	booleans        map[string]bool
	model           string
	mode            string
	values          map[string]string // config option id → current value
	cost            float64           // US dollars the session has cost so far
	costInitialized bool

	// planID names the plan item of the current turn.
	planID atomic.Pointer[string]

	// Owned by the run goroutine.
	tools map[string]*nodev1.Item
}

// stream is the text or thought item chunks are being appended to.
type stream struct {
	id        string
	kind      string // "text" or "thought"
	messageID string
	text      strings.Builder
}

// newRenderer initializes the tool and subagent state used by both ACP
// notifications and the OpenCode server's event stream.
func newRenderer() *conn {
	return &conn{
		events:              make(chan driver.Event, 256),
		childSessionTool:    make(map[string]string),
		childStreams:        make(map[string]*stream),
		subagentTasks:       make(map[string]*nodev1.Task),
		watchedAgySubagents: make(map[string]bool),
		subagentParentTools: make(map[string]*nodev1.Item),
		tools:               make(map[string]*nodev1.Item),
	}
}

func newConn(w rpc.Writer, exited <-chan struct{}, spec driver.Spec) *conn {
	c := newRenderer()
	c.connID = ids.New()[:8]
	c.peer = rpc.New(w, exited, "2.0")
	c.spec = spec
	c.cliPath = envValue(spec.Env, "TETHER_CLI")
	c.ready = make(chan struct{})
	c.subagentCtx, c.cancelSubagents = context.WithCancel(context.Background())
	c.pending = make(map[string]pendingRequest)
	c.sessionAllows = make(map[string]bool)
	return c
}

func (c *conn) permID(id json.RawMessage) string   { return "perm-" + c.connID + "-" + rpc.Key(id) }
func (c *conn) elicitID(id json.RawMessage) string { return "elicit-" + c.connID + "-" + rpc.Key(id) }

func (c *conn) Events() <-chan driver.Event { return c.events }
func (c *conn) Err() error                  { return c.err }

func (c *conn) run() {
	readErr := c.p.ReadLines(func(line []byte) error { return c.peer.Dispatch(line, c) })
	if readErr != nil {
		c.p.Close()
	}
	waitErr := c.p.Wait()
	c.cancelSubagents()
	c.emitMu.Lock()
	c.emitDone = true
	c.emitMu.Unlock()
	c.emitters.Wait()
	var handshakeErr error
	if e := c.failed.Load(); e != nil {
		handshakeErr = *e
	}
	c.err = errors.Join(handshakeErr, readErr, waitErr)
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
	if err := c.openSession(ctx); err != nil {
		c.failed.Store(&err)
		c.readyErr = err
		close(c.ready)
		c.p.Close()
		return
	}
	close(c.ready)
	c.emit(driver.Handle{Value: c.sessionID})
}

// opened tells whether the session is open.
func (c *conn) opened() bool {
	select {
	case <-c.ready:
		return c.readyErr == nil
	default:
		return false
	}
}

func initialize(ctx context.Context, peer *rpc.Peer, caps clientCapabilities) (initializeResult, error) {
	var init initializeResult
	raw, err := peer.CallContext(ctx, "initialize", initializeParams{
		ProtocolVersion:    protocolVersion,
		ClientCapabilities: caps,
		ClientInfo:         implementation{Name: "tether", Title: "Tether", Version: version.Version},
	})
	if err != nil {
		return init, fmt.Errorf("initialize: %w", err)
	}
	return init, json.Unmarshal(raw, &init)
}

func (c *conn) openSession(ctx context.Context) error {
	init, err := initialize(ctx, c.peer, clientCapabilities{
		Elicitation: &elicitationCapabilities{Form: &struct{}{}},
		Session: &sessionClientCapabilities{
			ConfigOptions: &configOptionsCapabilities{Boolean: &struct{}{}},
		},
	})
	if err != nil {
		return err
	}
	c.promptCaps = init.AgentCapabilities.PromptCapabilities
	c.hasSessionClose = init.AgentCapabilities.SessionCapabilities.Close != nil
	c.mu.Lock()
	c.supportsChildSessions = supportsOpenCodeChildSessions(init.AgentCapabilities.Meta)
	c.mu.Unlock()
	var addDirs []string
	if init.AgentCapabilities.SessionCapabilities.AdditionalDirectories != nil && len(c.extraDirs) > 0 {
		addDirs = c.extraDirs
	}
	var meta map[string]any
	// A remote session has no shell here to run "$TETHER_CLI" in.
	if c.agentID == "antigravity" && c.cliPath != "" && c.spec.Remote == nil && antigravitySupportsSystemPromptAppend(init.AgentCapabilities.Meta) {
		meta = map[string]any{
			"antigravity": map[string]any{
				"systemPrompt": map[string]any{
					"append": antigravityDelegationPrompt,
				},
			},
		}
	}
	newParams := newSessionParams{
		Cwd:                   c.spec.Cwd,
		McpServers:            mcpServers(c.spec.Remote, c.spec.ExtraMCPServers),
		AdditionalDirectories: addDirs,
		Meta:                  meta,
	}
	loadParams := loadSessionParams{
		SessionID:             c.spec.Resume,
		Cwd:                   c.spec.Cwd,
		McpServers:            mcpServers(c.spec.Remote, c.spec.ExtraMCPServers),
		AdditionalDirectories: addDirs,
		Meta:                  meta,
	}
	var setup sessionSetup
	var raw json.RawMessage
	switch {
	case c.spec.Resume != "" && init.AgentCapabilities.SessionCapabilities.Resume != nil:
		raw, err = c.peer.CallContext(ctx, "session/resume", loadParams)
		if err != nil {
			slog.Warn("acp session/resume failed, falling back to session/new", "agent", c.agentID, "err", err)
			c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, l10n.T("Couldn't resume the previous conversation; started a new one:")+err.Error()))
			raw, err = c.peer.CallContext(ctx, "session/new", newParams)
		} else {
			setup.SessionID = c.spec.Resume
			c.resumed = true
		}
	case c.spec.Resume != "" && init.AgentCapabilities.LoadSession:
		c.loading.Store(true)
		raw, err = c.peer.CallContext(ctx, "session/load", loadParams)
		c.loading.Store(false)
		if err != nil {
			slog.Warn("acp session/load failed, falling back to session/new", "agent", c.agentID, "err", err)
			c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, l10n.T("Couldn't resume the previous conversation; started a new one:")+err.Error()))
			raw, err = c.peer.CallContext(ctx, "session/new", newParams)
		} else {
			setup.SessionID = c.spec.Resume
			c.resumed = true
		}
	default:
		if c.spec.Resume != "" {
			c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, l10n.T("This agent can't resume the previous conversation; started a new one")))
		}
		raw, err = c.peer.CallContext(ctx, "session/new", newParams)
	}
	if err != nil {
		return fmt.Errorf("open session: %w", err)
	}
	if err := json.Unmarshal(raw, &setup); err != nil {
		return err
	}
	if setup.SessionID == "" {
		setup.SessionID = c.spec.Resume
	}
	if setup.SessionID == "" {
		return errors.New("open session: agent returned empty sessionId")
	}
	c.mu.Lock()
	c.sessionID = setup.SessionID
	c.mu.Unlock()
	c.updateConfig(setup.ConfigOptions, setup.Modes, setup.Models)
	if err := c.apply(ctx, c.spec.Settings); err != nil {
		slog.Warn("acp initial apply partial failure", "agent", c.agentID, "err", err)
	}
	return nil
}

// learnConfig records what the agent offers and runs with; c.mu is held.
func (c *conn) learnConfig(config []configOption, legacyModes *modeState, legacyModels *modelState) (driver.Catalog, driver.Selection) {
	o := parseOffer(c.agentID, config, legacyModes, legacyModels)
	if c.agentID == "antigravity" && len(o.catalog.Modes) > 0 {
		o.catalog.Modes = appendAntigravitySkipMode(o.catalog.Modes)
	}
	if o.modelConfig != "" || legacyModels != nil {
		c.modelConfig = o.modelConfig
	}
	if o.modeConfig != "" || legacyModes != nil {
		c.modeConfig = o.modeConfig
	}
	if len(o.booleans) > 0 || len(config) > 0 {
		c.booleans = o.booleans
	}
	if len(o.selection.Options) > 0 || len(config) > 0 {
		c.values = o.selection.Options
	}
	if o.selection.Model != "" {
		c.model = o.selection.Model
	}
	if c.skipPermissions {
		c.mode = antigravitySkipPermissionsMode
		o.selection.Mode = antigravitySkipPermissionsMode
	} else if o.selection.Mode != "" {
		c.mode = o.selection.Mode
	}
	return o.catalog, o.selection
}

// updateConfig learns a new option set and reports it.
func (c *conn) updateConfig(config []configOption, legacyModes *modeState, legacyModels *modelState) {
	c.mu.Lock()
	catalog, selection := c.learnConfig(config, legacyModes, legacyModels)
	c.mu.Unlock()
	c.emit(catalog)
	c.emit(selection)
}

// apply selects what s asks for and the agent does not run with yet: the
// model first, since the options may depend on it, then options and mode.
func (c *conn) apply(ctx context.Context, s driver.Settings) error {
	c.mu.Lock()
	model := c.model
	c.mu.Unlock()
	if s.Model != "" && s.Model != model {
		if err := c.selectModel(ctx, s.Model); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.Options)) {
		c.mu.Lock()
		value, offered := c.values[id]
		c.mu.Unlock()
		if offered && value != s.Options[id] {
			if err := c.setConfig(ctx, id, s.Options[id]); err != nil {
				return err
			}
		}
	}
	c.mu.Lock()
	mode := c.mode
	c.mu.Unlock()
	if s.Mode != "" && s.Mode != mode {
		if c.agentID == "antigravity" && (s.Mode == antigravitySkipPermissionsMode) != c.skipPermissions {
			// --dangerously-skip-permissions is a CLI startup flag; restart and
			// seamlessly resume the session on the next turn.
			return driver.ErrRestart
		}
		if !c.skipPermissions {
			return c.selectMode(ctx, s.Mode)
		}
	}
	return nil
}

func (c *conn) selectModel(ctx context.Context, model string) error {
	c.mu.Lock()
	config := c.modelConfig
	c.mu.Unlock()
	if config != "" {
		return c.setConfig(ctx, config, model)
	}
	if _, err := c.peer.CallContext(ctx, "session/set_model", setModelParams{SessionID: c.sessionID, ModelID: model}); err != nil {
		return fmt.Errorf("select model %s: %w", model, err)
	}
	c.mu.Lock()
	c.model = model
	c.mu.Unlock()
	c.emit(driver.Selection{Model: model})
	return nil
}

func (c *conn) selectMode(ctx context.Context, mode string) error {
	c.mu.Lock()
	config := c.modeConfig
	c.mu.Unlock()
	if config != "" {
		return c.setConfig(ctx, config, mode)
	}
	if _, err := c.peer.CallContext(ctx, "session/set_mode", setModeParams{SessionID: c.sessionID, ModeID: mode}); err != nil {
		return fmt.Errorf("select mode %s: %w", mode, err)
	}
	c.mu.Lock()
	c.mode = mode
	c.mu.Unlock()
	c.emit(driver.Selection{Mode: mode})
	return nil
}

// setConfig sets a config option and learns the option set the agent
// answers with, which for a new model carries that model's options.
func (c *conn) setConfig(ctx context.Context, id, value string) error {
	c.mu.Lock()
	boolean := c.booleans[id]
	c.mu.Unlock()
	params := setConfigOptionParams{SessionID: c.sessionID, ConfigID: id, Value: wireValue(boolean, value)}
	if boolean {
		params.Type = "boolean"
	}
	raw, err := c.peer.CallContext(ctx, "session/set_config_option", params)
	if err != nil {
		return fmt.Errorf("set %s to %s: %w", id, value, err)
	}
	var res configOptionUpdate
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	// Some agents reply {} and push the updated options via config_option_update.
	if res.ConfigOptions != nil {
		c.updateConfig(res.ConfigOptions, nil, nil)
	}
	return nil
}

var acpImageTypes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/gif":  true,
	"image/webp": true,
	"image/bmp":  true,
}

var agyImageTypes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/webp": true,
	"image/bmp":  true,
}

const maxEmbeddedTextBytes = 256 << 10

func (c *conn) buildPrompt(in driver.Input) []any {
	if c.spec.Remote != nil && c.agentID != "antigravity" {
		in.Text = c.spec.Remote.Prompt("target MCP") + "\n\n" + in.Text
	}
	if len(in.Attachments) == 0 {
		return []any{textBlock{Type: "text", Text: in.Text}}
	}
	allowedImages := acpImageTypes
	if c.agentID == "antigravity" {
		allowedImages = agyImageTypes
	}
	var media []any
	var pathOnly []driver.Attachment
	for _, a := range in.Attachments {
		if c.promptCaps.Image {
			if mime, data, ok := driver.ReadImageBase64(a, allowedImages); ok {
				media = append(media, imageBlock{Type: "image", Data: data, MimeType: mime})
				continue
			}
		}
		pathOnly = append(pathOnly, a)
		if c.promptCaps.EmbeddedContext {
			if text, ok := readSmallText(a); ok {
				media = append(media, resourceBlock{
					Type: "resource",
					Resource: embeddedResource{
						URI:      "file://" + (&url.URL{Path: a.Path}).EscapedPath(),
						MimeType: a.MimeType,
						Text:     text,
					},
				})
			}
		}
	}
	var blocks []any
	if text := driver.TextWithFiles(in.Text, pathOnly); text != "" {
		blocks = append(blocks, textBlock{Type: "text", Text: text})
	}
	return append(blocks, media...)
}

func readSmallText(a driver.Attachment) (string, bool) {
	if a.Size > maxEmbeddedTextBytes {
		return "", false
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxEmbeddedTextBytes+1))
	if err != nil || len(data) == 0 || int64(len(data)) > maxEmbeddedTextBytes || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false
	}
	return string(data), true
}

func (c *conn) Send(in driver.Input) error {
	c.goEmit(func() {
		<-c.ready
		if c.readyErr != nil {
			return
		}
		planID := "plan-" + ids.New()
		c.planID.Store(&planID)
		c.mu.Lock()
		spent := c.cost
		hadCost := c.costInitialized
		c.mu.Unlock()
		raw, err := c.peer.Call("session/prompt", promptParams{SessionID: c.sessionID, Prompt: c.buildPrompt(in)})
		c.endStream()
		c.cancelAllPending(false)
		c.mu.Lock()
		var costDelta float64
		if c.costInitialized {
			if !hadCost && c.resumed {
				// First cost sample on a resumed session includes prior history; seed baseline only.
				costDelta = 0
			} else {
				costDelta = max(c.cost-spent, 0)
			}
		}
		usage := driver.Usage{CostUSD: costDelta}
		c.mu.Unlock()
		if errors.Is(err, rpc.ErrExited) {
			// The session ends the turn of an agent that exited, and tells why.
			return
		}
		if err != nil {
			c.emit(driver.TurnEnded{Err: err, Usage: usage})
			return
		}
		var res promptResult
		if uerr := json.Unmarshal(raw, &res); uerr != nil {
			c.emit(driver.TurnEnded{Err: fmt.Errorf("invalid prompt result: %w", uerr), Usage: usage})
			return
		}
		if res.Usage != nil {
			in, out, cacheRead, cacheWrite := normalizeACPUsage(c.agentID, res.Usage)
			usage.InputTokens = in
			usage.OutputTokens = out
			usage.CacheReadTokens = cacheRead
			usage.CacheWriteTokens = cacheWrite
		}
		c.emit(driver.TurnEnded{Err: stopError(res.StopReason), Usage: usage})
	})
	return nil
}

// normalizeACPUsage converts an ACP promptResult.Usage payload to driver.Usage
// semantics where inputTokens is total prompt tokens (uncached + cacheRead +
// cacheWrite). Different ACP agents disagree on whether inputTokens includes
// cachedReadTokens/cachedWriteTokens (e.g. Antigravity and Anthropic-backed
// OpenCode report uncached-only inputTokens, whereas Gemini reports inclusive
// promptTokenCount). When totalTokens is provided we disambiguate via the
// arithmetic identity; otherwise we fall back to known exclusive agents and
// the invariant that cached tokens cannot exceed total input.
func normalizeACPUsage(agentID string, u *promptUsage) (in, out, cacheRead, cacheWrite int64) {
	in = max(u.InputTokens, 0)
	out = max(u.OutputTokens, 0)
	thought := max(u.ThoughtTokens, 0)
	cacheRead = max(u.CachedReadTokens, 0)
	cacheWrite = max(u.CachedWriteTokens, 0)
	tot := max(u.TotalTokens, 0)

	cached := cacheRead + cacheWrite
	if cached > 0 {
		if tot > 0 {
			exclDist := min(abs64(tot-(in+cached+out)), abs64(tot-(in+cached+out+thought)))
			inclDist := min(abs64(tot-(in+out)), abs64(tot-(in+out+thought)))
			if exclDist < inclDist || cached > in {
				in += cached
			}
		} else if agentID == "antigravity" || agentID == "opencode" || cached > in {
			in += cached
		}
	}
	return in, out, cacheRead, cacheWrite
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func stopError(reason string) error {
	switch reason {
	case "end_turn", "cancelled":
		return nil
	case "refusal":
		return errors.New(l10n.T("The agent refused this request"))
	case "max_tokens":
		return errors.New(l10n.T("The reply hit the length limit"))
	case "max_turn_requests":
		return errors.New(l10n.T("Hit the per-turn request limit"))
	default:
		return fmt.Errorf(l10n.T("Turn ended: %s"), reason)
	}
}

// cancelAllPending settles every still-pending permission/elicitation request as cancelled.
func (c *conn) cancelAllPending(emitCanceled bool) error {
	c.mu.Lock()
	pending := c.pending
	c.pending = make(map[string]pendingRequest)
	c.mu.Unlock()
	var firstErr error
	var canceled []*nodev1.Item
	for _, req := range pending {
		if err := c.peer.Reply(req.id, req.cancel()); err != nil && firstErr == nil {
			firstErr = err
		}
		if emitCanceled && req.item != nil {
			cp := proto.Clone(req.item).(*nodev1.Item)
			if p := cp.GetPrompt(); p != nil {
				p.State = nodev1.PromptState_PROMPT_STATE_CANCELED
			}
			canceled = append(canceled, cp)
		}
	}
	// The caller may be the session's goroutine, which is who takes the events.
	if len(canceled) > 0 {
		c.goEmit(func() {
			for _, it := range canceled {
				c.emitItem(it)
			}
		})
	}
	return firstErr
}

// Interrupt cancels the turn; ACP has the client settle any open permission
// or elicitation requests as cancelled. Before the session is open there is
// no turn to cancel, so it ends the agent instead.
func (c *conn) Interrupt() error {
	if !c.opened() {
		return c.p.Close()
	}
	replyErr := c.cancelAllPending(true)
	notifyErr := c.peer.Notify("session/cancel", sessionParams{SessionID: c.sessionID})
	return errors.Join(replyErr, notifyErr)
}

func (c *conn) Apply(s driver.Settings) <-chan error {
	done := make(chan error, 1)
	c.goEmit(func() {
		<-c.ready
		if c.readyErr != nil {
			done <- c.readyErr
			return
		}
		done <- c.apply(context.Background(), s)
	})
	return done
}

func (c *conn) Close() error {
	c.cancelSubagents()
	if c.opened() {
		_ = c.cancelAllPending(false)
		if c.hasSessionClose && c.sessionID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, _ = c.peer.CallContext(ctx, "session/close", sessionParams{SessionID: c.sessionID})
			cancel()
		}
	}
	return c.p.Close()
}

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
	// Re-check under lock so a concurrent Interrupt() never causes a double JSON-RPC reply.
	var siblings []pendingRequest
	ruleKey, isSessionAllow := strings.CutPrefix(option, sessionAllowPrefix)
	c.mu.Lock()
	if _, stillPending := c.pending[prompt.Id]; !stillPending {
		c.mu.Unlock()
		return fmt.Errorf("prompt %s: %w", prompt.Id, driver.ErrPromptNotPending)
	}
	delete(c.pending, prompt.Id)
	if isSessionAllow && ruleKey != "" {
		for id, other := range c.pending {
			if other.ruleKey == ruleKey && other.allowOnceID != "" {
				delete(c.pending, id)
				siblings = append(siblings, other)
			}
		}
	}
	c.mu.Unlock()
	if err := c.peer.Reply(req.id, res); err != nil {
		return err
	}
	if len(siblings) > 0 {
		var settled []*nodev1.Item
		for _, sib := range siblings {
			_ = c.peer.Reply(sib.id, permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: sib.allowOnceID}})
			if sib.item != nil {
				cp := proto.Clone(sib.item).(*nodev1.Item)
				if p := cp.GetPrompt(); p != nil {
					p.State = nodev1.PromptState_PROMPT_STATE_ANSWERED
					p.AnswerOption = option
				}
				settled = append(settled, cp)
			}
		}
		if len(settled) > 0 {
			c.goEmit(func() {
				for _, it := range settled {
					c.emitItem(it)
				}
			})
		}
	}
	return nil
}

func (c *conn) emit(ev driver.Event) { c.events <- ev }

func (c *conn) emitItem(it *nodev1.Item) {
	c.emit(driver.Upsert{Item: proto.Clone(it).(*nodev1.Item)})
}

// Request handles the agent asking the client: permissions and form
// elicitations (ask_question). The client advertises no file system or terminal.
func (c *conn) Request(id json.RawMessage, method string, params json.RawMessage) error {
	switch method {
	case "session/request_permission":
		return c.handlePermission(id, params)
	case "elicitation/create", "session/elicitation", "_session/elicitation":
		return c.handleElicitation(id, method, params)
	default:
		return c.peer.ReplyError(id, rpc.MethodNotFound, "Tether does not handle "+method)
	}
}

func (c *conn) handlePermission(id json.RawMessage, params json.RawMessage) error {
	var p permissionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return c.peer.ReplyError(id, -32602, err.Error())
	}
	c.endStream()
	if strings.HasPrefix(p.ToolCall.ToolCallID, "interaction_") {
		return c.handleInteractionQuestion(id, &p)
	}
	remote := remoteTool(&p.ToolCall)
	call := c.updateTool(&p.ToolCall)
	if p.ToolCall.ToolCallID != "" {
		if toolIt, ok := c.tools[p.ToolCall.ToolCallID]; ok {
			c.emitItem(toolIt)
		}
	}

	var allowOnceID string
	var hasAllowAlways bool
	for _, o := range p.Options {
		kind := optionKind(o.Kind)
		if kind == nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE && allowOnceID == "" {
			allowOnceID = o.OptionID
		}
		if kind == nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ALWAYS {
			hasAllowAlways = true
		}
	}

	if c.spec.Remote != nil {
		// Only the remote tools may act: anything else would act on this
		// machine, not the workspace's. Reading there needs no approval, as
		// with the built-ins.
		if remote == "" || (c.spec.ReadOnly && !slices.Contains(tools.ReadOnly, remote)) {
			c.emitItem(notice(nodev1.NoticeLevel_NOTICE_LEVEL_WARNING, l10n.T("Refused a tool that would run on the hub instead of the workspace's machine:")+" "+firstNonEmpty(call.Title, call.Name)))
			for _, o := range p.Options {
				if optionKind(o.Kind) == nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY {
					return c.peer.Reply(id, permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: o.OptionID}})
				}
			}
			return c.peer.Reply(id, permissionResult{Outcome: permissionOutcome{Outcome: "cancelled"}})
		}
		if allowOnceID != "" && slices.Contains(tools.ReadOnly, remote) {
			return c.peer.Reply(id, permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: allowOnceID}})
		}
	}

	// Auto-approve clean invocations of Tether's own authenticated orchestration CLI
	// (nodes/delegate/thread) so multi-agent coordination never spams the user with
	// redundant approval dialogs when an agent invokes "$TETHER_CLI".
	if !c.spec.ReadOnly && allowOnceID != "" && c.cliPath != "" && call.Kind == nodev1.ToolKind_TOOL_KIND_SHELL {
		c.mu.Lock()
		mode := c.mode
		c.mu.Unlock()
		if mode != "plan" && mode != "read-only" {
			cmd := strings.TrimSpace(firstNonEmpty(call.GetShell().GetCommand(), call.Title))
			if _, ok := isTetherOrchInvocation(cmd, c.cliPath); ok {
				return c.peer.Reply(id, permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: allowOnceID}})
			}
		}
	}

	rule := sessionRuleForWithCLI(call, p.ToolCall.RawInput, c.cliPath)
	if allowOnceID != "" && rule.Key != "" {
		c.mu.Lock()
		alreadyAllowed := c.sessionAllows[rule.Key]
		c.mu.Unlock()
		if alreadyAllowed {
			return c.peer.Reply(id, permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: allowOnceID}})
		}
	}

	body := approvalBody(call)
	if warning := extractSecurityWarning(p.Options); warning != "" {
		if body != "" {
			body = l10n.T("> **Security note**:") + warning + "\n\n" + body
		} else {
			body = l10n.T("> **Security note**:") + warning
		}
	}

	prompt := &nodev1.Prompt{
		Kind:     nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL,
		State:    nodev1.PromptState_PROMPT_STATE_PENDING,
		Title:    l10n.T("Allow") + firstNonEmpty(call.Title, call.Name, l10n.T("this action")) + l10n.T("?"),
		ToolItem: p.ToolCall.ToolCallID,
		Body:     body,
	}
	syntheticInserted := false
	for _, o := range p.Options {
		kind := optionKind(o.Kind)
		prompt.Options = append(prompt.Options, &nodev1.PromptOption{
			Id:    o.OptionID,
			Label: optionLabel(o, kind),
			Kind:  kind,
		})
		if !hasAllowAlways && !syntheticInserted && kind == nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE && rule.Key != "" {
			prompt.Options = append(prompt.Options, &nodev1.PromptOption{
				Id:    sessionAllowPrefix + rule.Key,
				Label: rule.Label,
				Kind:  nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ALWAYS,
			})
			syntheticInserted = true
		}
	}
	it := &nodev1.Item{Id: c.permID(id), Body: &nodev1.Item_Prompt{Prompt: prompt}}
	c.mu.Lock()
	c.pending[it.Id] = pendingRequest{
		id:          id,
		toolCallID:  p.ToolCall.ToolCallID,
		ruleKey:     rule.Key,
		allowOnceID: allowOnceID,
		item:        it,
		reply: func(_ *nodev1.Prompt, option string) (any, error) {
			if ruleKey, ok := strings.CutPrefix(option, sessionAllowPrefix); ok {
				c.mu.Lock()
				c.sessionAllows[ruleKey] = true
				c.mu.Unlock()
				return permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: allowOnceID}}, nil
			}
			return permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: option}}, nil
		},
		cancel: func() any {
			return permissionResult{Outcome: permissionOutcome{Outcome: "cancelled"}}
		},
	}
	c.mu.Unlock()
	c.emitItem(it)
	return nil
}

// handleInteractionQuestion renders formless Antigravity interaction_ permission
// requests as interactive question cards.
func (c *conn) handleInteractionQuestion(id json.RawMessage, p *permissionParams) error {
	q := &nodev1.PromptQuestion{Question: firstNonEmpty(deref(p.ToolCall.Title), l10n.T("Choose"))}
	optionByLabel := make(map[string]string, len(p.Options))
	optionByID := make(map[string]bool, len(p.Options))
	for _, o := range p.Options {
		label := firstNonEmpty(o.Name, o.OptionID)
		q.Choices = append(q.Choices, &nodev1.PromptChoice{Label: label})
		if _, dup := optionByLabel[label]; !dup {
			optionByLabel[label] = o.OptionID
		}
		optionByID[o.OptionID] = true
	}
	prompt := &nodev1.Prompt{
		Kind:     nodev1.PromptKind_PROMPT_KIND_QUESTION,
		State:    nodev1.PromptState_PROMPT_STATE_PENDING,
		Title:    firstNonEmpty(c.agentTitle, l10n.T("The agent")) + l10n.T(" has a question"),
		ToolItem: p.ToolCall.ToolCallID,
		Options: []*nodev1.PromptOption{
			{Id: elicitation.OptionAllow, Label: l10n.T("Submit answer"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE},
			{Id: elicitation.OptionDeny, Label: l10n.T("Don't answer"), Kind: nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY},
		},
		Questions: []*nodev1.PromptQuestion{q},
	}
	it := &nodev1.Item{Id: c.permID(id), Body: &nodev1.Item_Prompt{Prompt: prompt}}
	c.mu.Lock()
	c.pending[it.Id] = pendingRequest{
		id:   id,
		item: it,
		reply: func(answered *nodev1.Prompt, option string) (any, error) {
			if option != elicitation.OptionAllow {
				return permissionResult{Outcome: permissionOutcome{Outcome: "cancelled"}}, nil
			}
			ans := answered.Questions[0].Answer
			if len(ans) != 1 {
				return nil, errors.New(l10n.T("Choose an option"))
			}
			oid, ok := optionByLabel[ans[0]]
			if !ok && optionByID[ans[0]] {
				oid, ok = ans[0], true
			}
			if !ok {
				return nil, errors.New(l10n.T("This question only accepts one of the given options"))
			}
			return permissionResult{Outcome: permissionOutcome{Outcome: "selected", OptionID: oid}}, nil
		},
		cancel: func() any {
			return permissionResult{Outcome: permissionOutcome{Outcome: "cancelled"}}
		},
	}
	c.mu.Unlock()
	c.emitItem(it)
	return nil
}

func (c *conn) handleElicitation(id json.RawMessage, method string, params json.RawMessage) error {
	form, err := elicitation.Parse(params, firstNonEmpty(c.agentTitle, l10n.T("The agent"))+l10n.T(" has a question"))
	if err != nil {
		return c.peer.ReplyError(id, -32602, err.Error())
	}
	c.endStream()
	wrap := func(res elicitation.Result) any {
		if method == "session/elicitation" || method == "_session/elicitation" {
			return legacyElicitationResult{Action: res}
		}
		return res
	}
	it := &nodev1.Item{Id: c.elicitID(id), Body: &nodev1.Item_Prompt{Prompt: form.Prompt}}
	c.mu.Lock()
	c.pending[it.Id] = pendingRequest{
		id:   id,
		item: it,
		reply: func(answered *nodev1.Prompt, option string) (any, error) {
			res, err := form.Reply(answered, option)
			if err != nil {
				return nil, err
			}
			return wrap(res), nil
		},
		cancel: func() any { return wrap(elicitation.Cancel()) },
	}
	c.mu.Unlock()
	c.emitItem(it)
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Notification handles session/update and $/cancel_request. Decode errors are
// logged and skipped so unexpected agent payloads never kill a live session.
func (c *conn) Notification(method string, params json.RawMessage) error {
	if method == "$/cancel_request" {
		var n cancelRequestNotification
		if json.Unmarshal(params, &n) == nil && len(n.RequestID) > 0 {
			c.cancelRequestByID(n.RequestID)
		}
		return nil
	}
	if method != "session/update" {
		return nil
	}
	var n sessionNotification
	if err := json.Unmarshal(params, &n); err != nil {
		slog.Debug("acp ignoring malformed session/update", "err", err)
		return nil
	}
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if n.SessionID != "" && sid != "" && n.SessionID != sid {
		if parentToolID := c.resolveChildSessionParent(n.SessionID, n.Update); parentToolID != "" {
			c.handleChildSessionUpdate(n.SessionID, parentToolID, n.Update)
		}
		return nil
	}
	var kind updateKind
	if err := json.Unmarshal(n.Update, &kind); err != nil {
		slog.Debug("acp ignoring malformed update kind", "err", err)
		return nil
	}
	if c.loading.Load() {
		switch kind.SessionUpdate {
		case "available_commands_update", "config_option_update", "current_mode_update", "usage_update":
		default:
			return nil
		}
	}
	switch kind.SessionUpdate {
	case "agent_message_chunk", "agent_thought_chunk":
		var chunk contentChunk
		if err := json.Unmarshal(n.Update, &chunk); err != nil {
			slog.Debug("acp ignoring malformed content chunk", "err", err)
			return nil
		}
		if chunk.Content.Type == "text" && chunk.Content.Text != "" {
			c.appendStream(strings.TrimSuffix(strings.TrimPrefix(kind.SessionUpdate, "agent_"), "_chunk"), chunk.MessageID, chunk.Content.Text)
		}
	case "user_message_chunk":
		// A live session holds what the user said already.
		if !c.replay {
			return nil
		}
		var chunk contentChunk
		if err := json.Unmarshal(n.Update, &chunk); err != nil {
			slog.Debug("acp ignoring malformed content chunk", "err", err)
			return nil
		}
		if chunk.Content.Type == "text" && chunk.Content.Text != "" {
			// Each message of the user opens a turn, which has a plan of its own.
			c.planID.Store(nil)
			c.appendStream("user", chunk.MessageID, chunk.Content.Text)
		}
	case "tool_call", "tool_call_update":
		var u toolCallUpdate
		if err := json.Unmarshal(n.Update, &u); err != nil {
			slog.Debug("acp ignoring malformed tool_call", "err", err)
			return nil
		}
		c.endStream()
		call := c.updateTool(&u)
		c.emitItem(c.tools[u.ToolCallID])
		if call.Status == nodev1.ToolStatus_TOOL_STATUS_COMPLETED ||
			call.Status == nodev1.ToolStatus_TOOL_STATUS_FAILED ||
			call.Status == nodev1.ToolStatus_TOOL_STATUS_CANCELED {
			c.settlePendingForTool(u.ToolCallID, call.Status)
		}
	case "plan":
		var u planUpdate
		if err := json.Unmarshal(n.Update, &u); err != nil {
			slog.Debug("acp ignoring malformed plan", "err", err)
			return nil
		}
		c.endStream()
		pid := c.planID.Load()
		if pid == nil {
			fresh := c.newItemID("plan")
			c.planID.CompareAndSwap(nil, &fresh)
			pid = c.planID.Load()
		}
		c.emitItem(planItem(*pid, &u))
	case "current_mode_update":
		var u modeUpdate
		if err := json.Unmarshal(n.Update, &u); err != nil || u.CurrentModeID == "" {
			return nil
		}
		if c.skipPermissions {
			return nil
		}
		c.mu.Lock()
		c.mode = u.CurrentModeID
		c.mu.Unlock()
		c.emit(driver.Selection{Mode: u.CurrentModeID})
	case "config_option_update":
		var u configOptionUpdate
		if err := json.Unmarshal(n.Update, &u); err != nil {
			return nil
		}
		c.updateConfig(u.ConfigOptions, nil, nil)
	case "available_commands_update":
		var u commandsUpdate
		if err := json.Unmarshal(n.Update, &u); err != nil {
			return nil
		}
		c.emit(driver.Commands{List: slashCommands(&u)})
	case "usage_update":
		var u usageUpdate
		if err := json.Unmarshal(n.Update, &u); err != nil {
			return nil
		}
		if u.Cost != nil && strings.EqualFold(u.Cost.Currency, "USD") {
			c.mu.Lock()
			c.cost = u.Cost.Amount
			c.costInitialized = true
			c.mu.Unlock()
		}
		if u.Size > 0 {
			c.emit(driver.Context{UsedTokens: u.Used, WindowTokens: u.Size})
		}
	}
	return nil
}

func (c *conn) cancelRequestByID(reqID json.RawMessage) {
	var item *nodev1.Item
	c.mu.Lock()
	for _, id := range []string{c.permID(reqID), c.elicitID(reqID)} {
		if req, ok := c.pending[id]; ok {
			delete(c.pending, id)
			item = req.item
			break
		}
	}
	c.mu.Unlock()
	if item != nil {
		cp := proto.Clone(item).(*nodev1.Item)
		if p := cp.GetPrompt(); p != nil {
			p.State = nodev1.PromptState_PROMPT_STATE_CANCELED
		}
		c.emitItem(cp)
	}
}

// settlePendingForTool retires any still-pending prompt bound to toolCallID once
// the agent reports the tool reached a terminal status (e.g. auto-approved or
// cancelled internally without a separate $/cancel_request), so already-resolved
// commands never stay stuck on the UI asking the user to approve them.
func (c *conn) settlePendingForTool(toolCallID string, status nodev1.ToolStatus) {
	if toolCallID == "" {
		return
	}
	var settled []*nodev1.Item
	c.mu.Lock()
	for id, req := range c.pending {
		if req.toolCallID != toolCallID {
			continue
		}
		delete(c.pending, id)
		if req.item == nil {
			continue
		}
		cp := proto.Clone(req.item).(*nodev1.Item)
		if p := cp.GetPrompt(); p != nil {
			if status == nodev1.ToolStatus_TOOL_STATUS_COMPLETED &&
				p.Kind == nodev1.PromptKind_PROMPT_KIND_TOOL_APPROVAL &&
				req.allowOnceID != "" {
				p.State = nodev1.PromptState_PROMPT_STATE_ANSWERED
				p.AnswerOption = req.allowOnceID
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

// slashCommands maps the commands an agent offers; a client calls one by
// sending "/name args" as the prompt.
func slashCommands(u *commandsUpdate) []*nodev1.SlashCommand {
	list := make([]*nodev1.SlashCommand, 0, len(u.AvailableCommands))
	for _, ac := range u.AvailableCommands {
		cmd := &nodev1.SlashCommand{Name: ac.Name, Description: ac.Description}
		if ac.Input != nil {
			cmd.ArgumentHint = ac.Input.Hint
		}
		list = append(list, cmd)
	}
	return list
}

// appendStream adds a chunk to the open text or thought item, opening a new
// one when the kind or the message changes. The stream is shared with the
// goroutine that ends turns, so it changes under c.mu; events go out after
// the lock is released, since the session may be waiting on it.
func (c *conn) appendStream(kind, messageID, text string) {
	var events []driver.Event
	c.mu.Lock()
	s := c.stream
	if s == nil || s.kind != kind || (messageID != "" && messageID != s.messageID) {
		if s != nil {
			events = append(events, driver.Upsert{Item: streamItem(s, false)})
		}
		s = &stream{id: c.newItemID("acp"), kind: kind, messageID: messageID}
		c.stream = s
		events = append(events, driver.Upsert{Item: streamItem(s, true)})
	}
	s.text.WriteString(text)
	c.mu.Unlock()
	for _, ev := range append(events, driver.Delta{Item: s.id, Text: text}) {
		c.emit(ev)
	}
}

// endStream finishes the open text or thought item, if any.
func (c *conn) endStream() {
	c.mu.Lock()
	s := c.stream
	c.stream = nil
	var final *nodev1.Item
	if s != nil {
		final = streamItem(s, false)
	}
	c.mu.Unlock()
	if final != nil {
		c.emit(driver.Upsert{Item: final})
	}
}

func streamItem(s *stream, streaming bool) *nodev1.Item {
	switch s.kind {
	case "thought":
		return &nodev1.Item{Id: s.id, Body: &nodev1.Item_Reasoning{Reasoning: &nodev1.Reasoning{Text: s.text.String(), Streaming: streaming}}}
	case "user":
		return &nodev1.Item{Id: s.id, Body: &nodev1.Item_User{User: &nodev1.UserMessage{Text: s.text.String()}}}
	}
	return &nodev1.Item{Id: s.id, Body: &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: s.text.String(), Streaming: streaming}}}
}

// newItemID names an item the agent does not name. The items of a replayed
// conversation are named by their place in it, so that reading it again
// names them the same.
func (c *conn) newItemID(prefix string) string {
	if c.replay {
		return prefix + "-r" + strconv.FormatInt(c.replayed.Add(1), 10)
	}
	return prefix + "-" + ids.New()
}

// updateTool merges a tool call or an update of one into the tool's item.
func (c *conn) updateTool(u *toolCallUpdate) *nodev1.ToolCall {
	if c.spec.Remote != nil {
		unwrapRemoteTool(u)
	}
	it, ok := c.tools[u.ToolCallID]
	if !ok {
		it = &nodev1.Item{Id: u.ToolCallID, Body: &nodev1.Item_Tool{Tool: &nodev1.ToolCall{
			Kind:   nodev1.ToolKind_TOOL_KIND_OTHER,
			Status: nodev1.ToolStatus_TOOL_STATUS_RUNNING,
		}}}
		c.tools[u.ToolCallID] = it
	}
	call := it.GetTool()
	if u.Kind != nil {
		call.Kind = toolKind(*u.Kind)
		if call.Name == "" {
			call.Name = *u.Kind
		}
	}
	if u.Name != nil && *u.Name != "" {
		call.Name = *u.Name
	}
	if u.Title != nil && *u.Title != "" {
		call.Title = *u.Title
	}
	if call.Title == "" && len(u.Locations) > 0 && u.Locations[0].Path != "" {
		call.Title = u.Locations[0].Path
	}
	if u.Status != nil {
		call.Status = toolStatus(*u.Status)
	}
	rawIn := u.RawInput
	if len(rawIn) == 0 || bytes.Equal(bytes.TrimSpace(rawIn), []byte("null")) {
		rawIn = u.Args
	}
	if len(rawIn) > 0 && !bytes.Equal(bytes.TrimSpace(rawIn), []byte("null")) {
		call.Input = structOf(rawIn)
		if call.Kind == nodev1.ToolKind_TOOL_KIND_SHELL {
			var in map[string]any
			if json.Unmarshal(rawIn, &in) == nil {
				cmd := firstPresent(in, "command", "CommandLine", "command_line", "commandLine")
				cwd, _ := firstPresent(in, "cwd", "Cwd", "WorkingDirectory", "working_dir").(string)
				desc, _ := firstPresent(in, "toolSummary", "tool_summary", "description").(string)
				sh := call.GetShell()
				if sh == nil {
					sh = &nodev1.ShellDetail{}
					call.Detail = &nodev1.ToolCall_Shell{Shell: sh}
				}
				sh.Command = commandText(cmd, call.Title)
				if cwd != "" {
					sh.Cwd = cwd
				}
				if desc != "" {
					call.Title = desc
				}
			}
		}
	}
	if u.Content != nil {
		applyContent(call, *u.Content)
	}
	if len(u.RawOutput) > 0 && !bytes.Equal(bytes.TrimSpace(u.RawOutput), []byte("null")) {
		applyRawOutput(call, u.RawOutput, u.Content != nil)
	}
	if it.ParentToolId == "" {
		c.applySubagentMeta(it, call, u)
	}
	return call
}

func firstPresent(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, isStr := v.(string); isStr && s == "" {
				continue
			}
			return v
		}
	}
	return nil
}

func applyRawOutput(call *nodev1.ToolCall, raw json.RawMessage, hadContent bool) {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil {
		if call.Kind == nodev1.ToolKind_TOOL_KIND_SHELL {
			if code, ok := extractExitCode(obj); ok {
				sh := call.GetShell()
				if sh == nil {
					sh = &nodev1.ShellDetail{Command: call.Title}
					call.Detail = &nodev1.ToolCall_Shell{Shell: sh}
				}
				sh.ExitCode = &code
			}
		}
		if !hadContent {
			if text := extractStructuredOutput(obj); text != "" {
				call.Output = text
				return
			}
		}
	}
	if !hadContent && call.Output == "" {
		call.Output = rawText(raw)
	}
}

func extractExitCode(obj map[string]any) (int32, bool) {
	for _, k := range []string{"exitCode", "exit_code", "exit"} {
		if n, ok := asInt32(obj[k]); ok {
			return n, true
		}
	}
	if meta, ok := obj["metadata"].(map[string]any); ok {
		for _, k := range []string{"exit", "exitCode", "exit_code"} {
			if n, ok := asInt32(meta[k]); ok {
				return n, true
			}
		}
	}
	return 0, false
}

func extractStructuredOutput(obj map[string]any) string {
	for _, k := range []string{"combinedOutput", "combined_output", "output", "stdout"} {
		if s, ok := obj[k].(string); ok && s != "" {
			return s
		}
	}
	if meta, ok := obj["metadata"].(map[string]any); ok {
		if s, ok := meta["output"].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func asInt32(v any) (int32, bool) {
	switch n := v.(type) {
	case float64:
		return int32(n), true
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 32)
		if err == nil {
			return int32(i), true
		}
	}
	return 0, false
}

// applyContent merges the call's output and file changes with content.
func applyContent(call *nodev1.ToolCall, content []toolContent) {
	var out []string
	var changes []*nodev1.FileChange
	for _, tc := range content {
		switch tc.Type {
		case "content":
			if tc.Content != nil && tc.Content.Type == "text" {
				out = append(out, tc.Content.Text)
			}
		case "diff":
			change := &nodev1.FileChange{Path: tc.Path, Kind: nodev1.FileChangeKind_FILE_CHANGE_KIND_UPDATE}
			old := ""
			if tc.OldText == nil {
				change.Kind = nodev1.FileChangeKind_FILE_CHANGE_KIND_ADD
			} else {
				old = *tc.OldText
			}
			change.UnifiedDiff = diff.Unified(tc.Path, old, tc.NewText)
			changes = append(changes, change)
		}
	}
	if len(out) > 0 {
		call.Output = strings.Join(out, "\n")
	}
	if len(changes) > 0 {
		call.Detail = &nodev1.ToolCall_FileChanges{FileChanges: &nodev1.FileChangesDetail{Changes: changes}}
	}
}

func approvalBody(call *nodev1.ToolCall) string {
	if changes := call.GetFileChanges().GetChanges(); len(changes) > 0 {
		var b strings.Builder
		for _, ch := range changes {
			fmt.Fprintf(&b, "```diff\n%s```\n", ch.UnifiedDiff)
		}
		return b.String()
	}
	if cmd := call.GetShell().GetCommand(); cmd != "" {
		return fmt.Sprintf("```sh\n%s\n```", cmd)
	}
	if call.Input != nil {
		pretty, _ := json.MarshalIndent(call.Input.AsMap(), "", "  ")
		return fmt.Sprintf("```json\n%s\n```", pretty)
	}
	return ""
}

func planItem(id string, u *planUpdate) *nodev1.Item {
	list := &nodev1.TodoList{}
	for _, e := range u.Entries {
		state := nodev1.TodoState_TODO_STATE_PENDING
		switch e.Status {
		case "in_progress":
			state = nodev1.TodoState_TODO_STATE_IN_PROGRESS
		case "completed":
			state = nodev1.TodoState_TODO_STATE_COMPLETED
		}
		list.Todos = append(list.Todos, &nodev1.Todo{Text: e.Content, State: state})
	}
	return &nodev1.Item{Id: id, Body: &nodev1.Item_Todos{Todos: list}}
}

func toolKind(kind string) nodev1.ToolKind {
	switch kind {
	case "execute":
		return nodev1.ToolKind_TOOL_KIND_SHELL
	case "read":
		return nodev1.ToolKind_TOOL_KIND_READ
	case "edit", "delete", "move":
		return nodev1.ToolKind_TOOL_KIND_EDIT
	case "search":
		return nodev1.ToolKind_TOOL_KIND_SEARCH
	case "fetch":
		return nodev1.ToolKind_TOOL_KIND_FETCH
	default:
		return nodev1.ToolKind_TOOL_KIND_OTHER
	}
}

func toolStatus(status string) nodev1.ToolStatus {
	switch status {
	case "completed":
		return nodev1.ToolStatus_TOOL_STATUS_COMPLETED
	case "failed":
		return nodev1.ToolStatus_TOOL_STATUS_FAILED
	case "cancelled", "canceled":
		return nodev1.ToolStatus_TOOL_STATUS_CANCELED
	default:
		return nodev1.ToolStatus_TOOL_STATUS_RUNNING
	}
}

func optionKind(kind string) nodev1.PromptOptionKind {
	switch kind {
	case "allow_once":
		return nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ONCE
	case "allow_always", "allow_session", "allow_for_session":
		return nodev1.PromptOptionKind_PROMPT_OPTION_KIND_ALLOW_ALWAYS
	case "reject_once", "reject_always":
		return nodev1.PromptOptionKind_PROMPT_OPTION_KIND_DENY
	default:
		return nodev1.PromptOptionKind_PROMPT_OPTION_KIND_CHOICE
	}
}

// commandText renders a shell command given as a string or an argv list.
func commandText(cmd any, fallback string) string {
	switch v := cmd.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, len(v))
		for i, p := range v {
			parts[i] = fmt.Sprint(p)
		}
		return strings.Join(parts, " ")
	default:
		return fallback
	}
}

// rawText shows a raw tool output: strings as they are, anything else as JSON.
func rawText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func structOf(raw json.RawMessage) *structpb.Struct {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	s, _ := structpb.NewStruct(m)
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func notice(level nodev1.NoticeLevel, text string) *nodev1.Item {
	return &nodev1.Item{
		Id:   "notice-" + ids.New(),
		Body: &nodev1.Item_Notice{Notice: &nodev1.Notice{Level: level, Text: text}},
	}
}
