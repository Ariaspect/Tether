// Package driver defines how a node talks to an agent CLI. Each driver speaks
// one agent protocol and reports what the agent does as normalized items.
package driver

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
)

// Driver starts conversations with one kind of agent.
type Driver interface {
	// Agent describes the CLI as installed: id, title, version, or why it is
	// unavailable. Cheap; runs on every refresh.
	Agent(ctx context.Context) *nodev1.Agent
	// Probe asks the CLI what it offers without starting a turn: models with
	// their options, modes, agent options, defaults, supports_plan, warning.
	// It may take seconds; the manager caches the result per CLI version.
	Probe(ctx context.Context) (*nodev1.Agent, error)
	// Start launches the agent process. A non-empty spec.Resume continues the
	// conversation the agent knows by that handle.
	Start(ctx context.Context, spec Spec) (Conn, error)
	// Interactive is the command line of the agent's own interactive CLI,
	// which a terminal runs to show its native interface.
	Interactive() []string
}

// Settings is what a conversation runs with.
type Settings struct {
	Model   string
	Mode    string
	Plan    bool
	Options map[string]string // option id → value; absent = the option's default
}

type Spec struct {
	Cwd    string
	Resume string
	// Fork, when true alongside Resume, instructs drivers that support native
	// CLI session forking (e.g. Claude --fork-session) to branch into a new
	// conversation handle instead of mutating the resumed conversation.
	Fork     bool
	ReadOnly bool
	Settings Settings
	// Report the native turn ID so local history sync can skip its own turns.
	TrackNativeTurns bool
	// An observed Codex thread already has a writer in the shared App Server.
	UseSharedCodex bool
	// Serve the CLI and Tether from the same agent process.
	InteractiveServer bool
	// Extra KEY=VALUE environment variables injected into the agent subprocess.
	Env []string
	// ExtraMCPServers are additional stdio MCP servers (e.g. from enabled node
	// plugins) attached to the session alongside any Remote tools.
	ExtraMCPServers []MCPServer
	// Remote, when set, has the agent work on another machine: Cwd is then a
	// scratch directory of the session on this node, and the agent's file
	// and shell tools are replaced by those Remote.Tools serves.
	Remote *Remote
	// Network, when set, has the agent's sandbox, if it has one, let it reach
	// the network: it works on another machine over ssh.
	Network bool
}

// MCPServer describes a stdio MCP server attached to an agent session.
type MCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
}

// Remote is a workspace on another machine.
type Remote struct {
	// Target names the machine, e.g. "ssh:deck".
	Target string
	// Dir is the workspace directory there.
	Dir string
	// Tools is the command line of an MCP server on stdio serving the
	// tools of package node/target/tools for Dir on Target.
	Tools []string
}

// InteractiveResumer supplies arguments to append to an interactive CLI
// command to resume a native conversation. Nil means unsupported.
type InteractiveResumer interface {
	InteractiveResumeArgs(handle string) []string
}

// InteractiveServerDriver can expose an isolated endpoint for the native CLI.
type InteractiveServerDriver interface {
	SupportsInteractiveServer(version string) bool
}

// InteractiveServerConn supplies the CLI's connection arguments and private
// environment separately so authentication material stays out of argv.
type InteractiveServerConn interface {
	InteractiveClient(ctx context.Context) (args, env []string, err error)
}

// RemoteInteractive is a Driver whose interactive CLI can work on a
// workspace on another machine, with the tools Remote.Tools serves.
type RemoteInteractive interface {
	InteractiveRemote(r *Remote) []string
}

// ErrRemoteUnsupported tells that a driver cannot yet run an agent whose
// workspace is on another machine.
var ErrRemoteUnsupported = errors.New("this agent cannot work on a workspace on another machine yet; use Claude Code or Antigravity")

// ErrRestart tells that the agent takes the settings only in a new process.
var ErrRestart = errors.New("the agent must restart to apply these settings")

// ErrPromptNotPending tells that a prompt has already been resolved or canceled
// on the driver side before the caller answered it.
var ErrPromptNotPending = errors.New("prompt is no longer pending")

// ErrSteerQueue tells Session that mid-turn steering cannot be consumed right
// now (e.g. a discussion room already in synthesis or its final round) and the
// message should be queued for a subsequent turn without interrupting the active one.
var ErrSteerQueue = errors.New("steer cannot be delivered mid-turn; enqueue instead")

// Attachment is a file uploaded by the user and attached to a message.
type Attachment struct {
	ID       string
	Name     string
	MimeType string
	Size     int64
	Path     string // absolute path on the node
}

// Input is one user message sent to an agent.
type Input struct {
	Text        string
	Attachments []Attachment
}

// MaxInlineImageBytes bounds images embedded as base64 in a prompt.
const MaxInlineImageBytes = 10 << 20

// SniffImageMime reads the leading bytes of path and reports its detected
// image MIME type when it is in allowed.
func SniffImageMime(path string, allowed map[string]bool) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	var head [512]byte
	n, _ := f.Read(head[:])
	if n == 0 {
		return "", false
	}
	mime := http.DetectContentType(head[:n])
	return mime, allowed[mime]
}

// ReadImageBase64 reads a's file as base64 when its sniffed MIME type is in
// allowed and its size does not exceed MaxInlineImageBytes.
func ReadImageBase64(a Attachment, allowed map[string]bool) (mimeType, b64 string, ok bool) {
	return ReadImageBase64Limit(a, allowed, MaxInlineImageBytes)
}

// ReadImageBase64Limit is ReadImageBase64 with a driver-specific byte cap
// (e.g. Anthropic's 5 MiB Messages API image limit).
func ReadImageBase64Limit(a Attachment, allowed map[string]bool, maxBytes int64) (mimeType, b64 string, ok bool) {
	if maxBytes <= 0 || a.Size > maxBytes {
		return "", "", false
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(data) == 0 || int64(len(data)) > maxBytes {
		return "", "", false
	}
	mime := http.DetectContentType(data)
	if !allowed[mime] {
		return "", "", false
	}
	return mime, base64.StdEncoding.EncodeToString(data), true
}

// TextWithFiles appends paths of attachments that are passed by file path
// rather than embedded inline, so every agent can read them with its tools.
func TextWithFiles(text string, files []Attachment) string {
	if len(files) == 0 {
		return text
	}
	var b strings.Builder
	if text != "" {
		b.WriteString(text)
		b.WriteString("\n\n")
	}
	b.WriteString("Attached files:\n")
	for _, f := range files {
		fmt.Fprintf(&b, "- %s: %s\n", f.Name, f.Path)
	}
	return strings.TrimRight(b.String(), "\n")
}

// Conn is a running agent process. Its methods are called from one goroutine.
type Conn interface {
	// Events delivers what the agent does. It is closed once the process has
	// exited; Err then tells why.
	Events() <-chan Event
	Err() error
	// Send starts a turn with the user's message.
	Send(in Input) error
	Interrupt() error
	// Answer settles a pending prompt item the driver emitted.
	Answer(prompt *nodev1.Item, option string, text string) error
	// Apply makes the conversation run with s. The channel yields once: nil
	// when the agent took s, ErrRestart, or why the agent refused.
	Apply(s Settings) <-chan error
	// Close stops the process.
	Close() error
}

// Event is one of the types below.
type Event interface{ event() }

// Upsert adds the item to the timeline or replaces the item with its id.
type Upsert struct{ Item *nodev1.Item }

// Delta appends text to an item, see the item types for which field.
type Delta struct {
	Item string
	Text string
}

// Handle is the agent's own id for the conversation, used to resume it.
type Handle struct{ Value string }

// NativeTurnStarted identifies a turn observed by the conversation driver.
type NativeTurnStarted struct{ ID string }

// ExternalUserMessage was submitted by a client outside Tether.
type ExternalUserMessage struct{ ID, Text string }

type ClaudeRemoteControl struct{ State *nodev1.ClaudeRemoteControl }

type ClaudeRemoteController interface {
	SetRemoteControl(enabled bool, name string) error
}

// CloudConnector attaches to an original Codex Cloud thread using the node's
// Codex account. The handle is private to the node and bound to that account.
type CloudConnector interface {
	CloudConversations(ctx context.Context) ([]CloudConversation, error)
	ConnectCloud(handle string) (Conn, error)
}

type CloudConnection interface {
	SendCloud(Input) (turnID string, err error)
}

// LocalThreadWatcher subscribes to a thread in an already running app server.
// It does not start a user turn or answer prompts on the thread.
type LocalThreadWatcher interface {
	WatchLocalThread(ctx context.Context, handle string, attached, changed func()) error
}

type CloudConversation struct {
	ID, Handle, Title, Repository, Model string
	Updated                              time.Time
	Active                               bool
}

// CloudHistory is history from the remote thread, including changes made by
// another client. IDs and turn IDs are stable across reconnects.
type CloudHistory struct {
	Items      []*nodev1.Item
	ActiveTurn string
	StartedAt  time.Time
	Waiting    bool
}

type CloudStatus struct{ Error string }

// Catalog reports what the agent offers, as a conversation tells it
// (ACP) or refines it (Claude's initialize). Nil fields are unchanged. The
// default values of options already known stay as probed, since a
// conversation reports the values it runs with.
type Catalog struct {
	Models  []*nodev1.AgentModel
	Modes   []*nodev1.AgentMode
	Options []*nodev1.AgentOption
}

// Selection reports what the conversation runs with now, as the agent says.
// Empty strings, a nil Plan and absent keys are unchanged.
type Selection struct {
	Model         string
	ResolvedModel string
	Mode          string
	Plan          *bool
	Options       map[string]string
}

// Context reports how full the conversation's context window is and, when
// the agent breaks it down, how it is spent.
type Context struct {
	UsedTokens, WindowTokens int64
	Categories               []*nodev1.ContextCategory
	CompactThreshold         int64
}

type Usage struct {
	InputTokens, OutputTokens         int64
	CacheReadTokens, CacheWriteTokens int64
	CostUSD                           float64
	// Pure API/generation elapsed time when reported by the driver; 0 lets the session measure from streaming.
	GenerationDuration time.Duration
}

// UsageLimitError fails a turn the agent's account usage limit stopped.
// Reset is when that limit resets; zero when the agent did not say.
type UsageLimitError struct {
	Reset time.Time
	Err   error
}

func (e *UsageLimitError) Error() string { return e.Err.Error() }
func (e *UsageLimitError) Unwrap() error { return e.Err }

// TurnEnded closes the turn Send started. Err is nil when it completed.
// UnconsumedSteers carries mid-turn steers accepted by the driver that the run
// ended without delivering, so the session can enqueue them as follow-up turns.
type TurnEnded struct {
	Err              error
	Usage            Usage
	UnconsumedSteers []string
}

// TaskUpdate creates or replaces one of the conversation's tasks, whole.
// Task.Name holds the agent's task id alone; the session makes it a
// resource name.
type TaskUpdate struct{ Task *nodev1.Task }

// Commands replaces the conversation's slash commands.
type Commands struct{ List []*nodev1.SlashCommand }

// DiscussionConfigUpdate replaces Session.discussion with an updated snapshot
// (bound participant child sessions and delta cursors).
type DiscussionConfigUpdate struct{ Config *nodev1.DiscussionConfig }

// RateLimits reports updated rate-limit windows observed on a running
// conversation; the node merges it into the agent's latest snapshot.
type RateLimits struct{ Limits *nodev1.AgentRateLimits }

func (Upsert) event()                 {}
func (Delta) event()                  {}
func (Handle) event()                 {}
func (NativeTurnStarted) event()      {}
func (ExternalUserMessage) event()    {}
func (ClaudeRemoteControl) event()    {}
func (CloudHistory) event()           {}
func (CloudStatus) event()            {}
func (Catalog) event()                {}
func (Selection) event()              {}
func (Context) event()                {}
func (TurnEnded) event()              {}
func (TaskUpdate) event()             {}
func (Commands) event()               {}
func (DiscussionConfigUpdate) event() {}
func (RateLimits) event()             {}

// Tasks is a Conn whose agent runs tasks that can be stopped and read. Its
// methods are called from the session's goroutine like Conn's; each channel
// yields once.
type Tasks interface {
	StopTask(id string) <-chan error
	TaskOutput(id string) <-chan TaskOutput
}

type TaskOutput struct {
	Text string
	Err  error
}

// Steerer is a Conn that can inject a follow-up user message mid-turn without
// interrupting the active turn (e.g. Codex turn/steer, Claude priority="now").
type Steerer interface {
	Steer(in Input) error
}

// WatchReceiver is a Conn that consumes watch callbacks directly while its
// session is RUNNING instead of waiting for the session to become idle.
type WatchReceiver interface {
	DeliverWatch(callbacks []*nodev1.WatchCallback) (busy bool)
}

// Forker is a Conn that can natively fork the active thread and return the
// forked conversation handle (e.g. Codex thread/fork).
type Forker interface {
	Fork(ctx context.Context) (string, error)
}

// Rollbacker is a Conn that can natively roll back the last numTurns turns
// on the active thread (e.g. Codex thread/revert).
type Rollbacker interface {
	Rollback(ctx context.Context, numTurns int) error
}

// Importer is a Driver whose agent keeps its conversations and tells them:
// the ones it has for a directory, and one of them read back, so that a
// session can take it over. Read gives a conversation's items in order, as
// a Conn's Upserts give them: without turns or times.
type Importer interface {
	Conversations(ctx context.Context, cwd string) ([]Conversation, error)
	Read(ctx context.Context, cwd, handle string) ([]*nodev1.Item, error)
}

// RateLimitReader is a Driver whose agent reports its account's rate limits.
type RateLimitReader interface {
	ReadRateLimits(ctx context.Context) (*nodev1.AgentRateLimits, error)
}

// Conversation is one an agent keeps.
type Conversation struct {
	Handle     string
	Cwd        string
	Title      string
	UpdateTime time.Time
}
