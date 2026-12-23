// Package terminal runs shells on pseudo-terminals for the node's clients.
package terminal

import (
	"bytes"
	"cmp"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	rpc "github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/node/store"

	"github.com/kheesu/tether/server/internal/l10n"
)

// Store persists tmux-backed terminals across node daemon hot-upgrades.
type Store interface {
	Terminals() ([]store.StoredTerminal, error)
	PutTerminal(t store.StoredTerminal) error
	DeleteTerminal(id string) error
}

const (
	// scrollback is how much recent output a newly attached client gets.
	scrollback = 256 << 10
	// viewerBacklog is how many chunks a client may fall behind before it is
	// dropped; it then reattaches and starts from a snapshot.
	viewerBacklog = 512
	killGrace     = 3 * time.Second
)

// Manager holds the node's terminals.
type Manager struct {
	publish         func(*nodev1.Event)
	store           Store
	tmuxBin         string
	tmuxSocket      string
	tmuxDefaultTerm string

	mu    sync.Mutex
	terms map[string]*Terminal
}

func NewManager(publish func(*nodev1.Event)) *Manager {
	return &Manager{publish: publish, terms: make(map[string]*Terminal)}
}

// EnablePersistence activates tmux-backed persistent terminals on an isolated
// tmux socket (when tmux is available on the host) and re-attaches any
// surviving sessions from st.
func (m *Manager) EnablePersistence(st Store, tmuxSocket string) {
	m.store = st
	m.tmuxSocket = tmuxSocket
	if path, err := exec.LookPath("tmux"); err == nil && tmuxSocket != "" {
		m.tmuxBin = path
		m.tmuxDefaultTerm = probeTmuxDefaultTerminal()
	}
	if m.tmuxBin == "" || m.store == nil {
		return
	}
	saved, err := m.store.Terminals()
	if err != nil {
		slog.Warn("load persisted terminals", "err", err)
		return
	}
	for _, rec := range saved {
		if rec.TmuxSession == "" || !m.tmuxHasSession(rec.TmuxSession) {
			_ = m.store.DeleteTerminal(rec.ID)
			continue
		}
		if err := m.reattachTmux(rec); err != nil {
			slog.Warn("reattach persisted tmux terminal", "id", rec.ID, "session", rec.TmuxSession, "err", err)
			_ = m.store.DeleteTerminal(rec.ID)
		}
	}
}

func probeTmuxDefaultTerminal() string {
	for _, name := range []string{"tmux-256color", "screen-256color"} {
		if exec.Command("infocmp", name).Run() == nil {
			return name
		}
	}
	return ""
}

func (m *Manager) tmuxCmd(args ...string) *exec.Cmd {
	// -u forces UTF-8 even when the node daemon started without LANG/LC_* (e.g. LaunchAgent).
	full := append([]string{"-u", "-f", "/dev/null", "-S", m.tmuxSocket}, args...)
	return exec.Command(m.tmuxBin, full...)
}

func (m *Manager) tmuxExitFile(id string) string {
	return filepath.Join(filepath.Dir(m.tmuxSocket), "tmux-exit-"+id)
}

func (m *Manager) tmuxHasSession(name string) bool {
	return m.tmuxCmd("has-session", "-t", name).Run() == nil
}

func (m *Manager) reattachTmux(rec store.StoredTerminal) error {
	cmd := m.tmuxCmd("attach-session", "-t", rec.TmuxSession)
	cmd.Dir = rec.Dir
	cmd.Env = terminalEnv(os.Environ(), runtime.GOOS)
	proc, err := startPTY(cmd, size{Cols: 80, Rows: 24})
	if err != nil {
		return err
	}
	var initial []byte
	if capOut, err := m.tmuxCmd("capture-pane", "-t", rec.TmuxSession, "-p", "-e", "-S", "-500").Output(); err == nil {
		initial = capOut
	}
	t := &Terminal{
		id:           rec.ID,
		workspace:    rec.Workspace,
		agent:        rec.Agent,
		session:      rec.Session,
		script:       rec.Script,
		shell:        rec.Shell,
		docked:       rec.Docked,
		tmuxSession:  rec.TmuxSession,
		tmuxExitFile: m.tmuxExitFile(rec.ID),
		resizeTmux:   m.resizeTmuxWindow,
		title:        rec.Title,
		created:      time.Unix(0, rec.CreateTime),
		dir:          rec.Dir,
		proc:         proc,
		spoke:        make(chan struct{}),
		done:         make(chan struct{}),
		viewers:      make(map[chan []byte]struct{}),
		output:       initial,
		osc:          newOSCScanner(),
		onStatus:     m.publishTerminal,
	}
	m.mu.Lock()
	m.terms[t.id] = t
	m.mu.Unlock()
	go m.run(t)
	return nil
}

func (m *Manager) resizeTmuxWindow(session string, ws size) {
	if m.tmuxBin == "" || session == "" {
		return
	}
	_ = m.tmuxCmd("resize-window", "-t", session, "-x", strconv.Itoa(int(ws.Cols)), "-y", strconv.Itoa(int(ws.Rows))).Run()
	// tmux defers applying TIOCSWINSZ to the inner pane PTY via a 100ms resize
	// coalesce timer on back-to-back resizes; wait past that timer so subsequent
	// writes immediately observe the new dimensions.
	time.Sleep(120 * time.Millisecond)
}

// Terminal is a shell on a pseudo-terminal.
type Terminal struct {
	id           string
	workspace    string
	agent        string
	session      string
	nativeMode   string
	script       string
	shell        string
	docked       bool
	tmuxSession  string // non-empty when backed by a persistent tmux session
	tmuxExitFile string
	resizeTmux   func(session string, ws size)
	created      time.Time
	// dir is where the shell started.
	dir  string
	proc ptyProcess
	// spoke closes once the shell first prints, done once it is gone.
	spoke    chan struct{}
	done     chan struct{}
	osc      *oscScanner
	onStatus func(*Terminal)

	mu              sync.Mutex
	title           string
	output          []byte
	viewers         map[chan []byte]struct{}
	exited          bool
	exitCode        int32
	attention       bool
	attentionReason string
	busy            bool
	lastCols        uint16
	lastRows        uint16
}

// Spec is what a terminal runs.
type Spec struct {
	Workspace, Dir string
	Session        string
	NativeMode     string
	Size           *nodev1.TerminalSize
	// Agent, when set, runs Argv: that agent's own interactive CLI.
	Agent *nodev1.Agent
	Argv  []string
	// Per-client credentials are passed only to the direct child.
	PrivateEnv []string
	// Script, when set, is typed into the login shell as if the person did.
	Script *nodev1.ProjectScript
	// File (slash-separated, relative to Dir) and 1-based Line (0 when none)
	// expand file variables in Script.Command before typing it into the shell.
	File string
	Line int32
	// Command, when set, is typed into the login shell once it prompts.
	Command string
	// Shell, when set, names a shell id from ListShells. Empty uses the default.
	Shell string
	// Docked marks terminals opened in a session's terminal pane or IDE panel.
	Docked bool
	// Remote, when set, is the local command line (ssh) that opens a login
	// shell in Dir on the workspace's target; Dir is then a path there, and
	// the local side runs in the home directory.
	Remote *Remote
}

// Remote is a shell on another machine.
type Remote struct {
	Relay rpc.TargetServiceClient
	Title string
	// Argv is the local command line of the terminal with id.
	Argv func(id string) ([]string, error)
}

// Create starts the requested (or default) shell in spec.Dir, or the agent's CLI,
// and types the script or command into the shell. When tmux persistence is enabled,
// the session runs inside a detached tmux session that survives node restarts.
func (m *Manager) Create(spec Spec) (*nodev1.Terminal, error) {
	if spec.Agent != nil && spec.Shell != "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Agent terminals can't choose a shell"))
	}
	var (
		argv     []string
		title    string
		shellID  string
		extraEnv []string
	)
	localDir := spec.Dir
	id := ids.New()
	switch {
	case spec.Remote != nil:
		if spec.Agent != nil || spec.Shell != "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("A terminal on another machine opens its login shell; it can't choose a shell or an agent"))
		}
		title = spec.Remote.Title
		if spec.Remote.Relay != nil {
			break
		}
		var err error
		if argv, err = spec.Remote.Argv(id); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err.Error()).WithCause(err)
		}
		localDir = home
	case spec.Agent != nil:
		if spec.Session == "" {
			spec.NativeMode = "standalone"
		}
		title = spec.Agent.Title
		argv = spec.Argv
		extraEnv = spec.PrivateEnv
	default:
		sh, err := resolveShell(probeShells(), spec.Shell)
		if err != nil {
			return nil, err
		}
		argv = sh.Argv
		title = sh.Title
		shellID = sh.ID
		extraEnv = sh.Env
	}
	initialCmd := strings.TrimSpace(spec.Command)
	if spec.Script != nil {
		title = spec.Script.Name
		var err error
		kind := ShellPOSIX
		if spec.Remote != nil && spec.Remote.Relay != nil && len(spec.Dir) >= 3 && spec.Dir[1:3] == ":/" {
			kind = ShellPowerShell
		} else if spec.Remote == nil {
			kind = shellKind(argv[0])
		}
		initialCmd, err = ExpandScriptCommand(spec.Script.Command, spec.Dir, spec.File, spec.Line, kind)
		if err != nil {
			return nil, err
		}
	}

	ws := winsize(spec.Size)
	env := terminalEnv(append(os.Environ(), extraEnv...), runtime.GOOS)
	var (
		proc         ptyProcess
		err          error
		tmuxSession  string
		tmuxExitFile string
	)

	// A live endpoint or history observer belongs to this daemon. An
	// independent tmux process could outlive it and advertise stale sync.
	// Never pass private credentials as tmux command-line arguments.
	persistent := len(spec.PrivateEnv) == 0 && spec.NativeMode != "live" && spec.NativeMode != "history"
	if spec.Remote != nil && spec.Remote.Relay != nil {
		proc, err = openRelayPTY(spec.Remote.Relay, spec.Dir, ws)
		if err != nil {
			return nil, err
		}
	} else if m.tmuxBin != "" && m.store != nil && persistent {
		candidate := "tether-" + id
		exitFile := m.tmuxExitFile(id)
		_ = os.Remove(exitFile)
		_ = os.MkdirAll(filepath.Dir(m.tmuxSocket), 0o700)
		// Configure server defaults idempotently on every Create (the isolated
		// tmux server may have been started by an older node build).
		tmuxArgs := []string{
			"start-server",
			";", "set-option", "-s", "escape-time", "10",
			";", "set-option", "-s", "-q", "terminal-overrides", "xterm-256color:Tc",
		}
		if m.tmuxDefaultTerm != "" {
			tmuxArgs = append(tmuxArgs, ";", "set-option", "-g", "default-terminal", m.tmuxDefaultTerm)
		}
		tmuxArgs = append(tmuxArgs,
			";", "new-session", "-d", "-s", candidate,
			"-x", fmt.Sprintf("%d", ws.Cols),
			"-y", fmt.Sprintf("%d", ws.Rows),
			"-c", localDir,
			"-e", "COLORTERM=truecolor",
		)
		if lang := envValue(env, "LANG"); lang != "" {
			tmuxArgs = append(tmuxArgs, "-e", "LANG="+lang)
		}
		tmuxArgs = append(tmuxArgs, "--")
		tmuxArgs = append(tmuxArgs, argv...)
		createCmd := m.tmuxCmd(tmuxArgs...)
		createCmd.Env = env
		if cerr := createCmd.Run(); cerr == nil {
			hook := fmt.Sprintf("run-shell \"printf %%s #{pane_dead_status} > %s\" ; kill-session -t %s", shellQuoteSingle(exitFile), candidate)
			_ = m.tmuxCmd(
				"set-option", "-t", candidate, "status", "off",
				";", "set-option", "-w", "-t", candidate, "window-size", "latest",
				";", "set-option", "-w", "-t", candidate, "remain-on-exit", "on",
				";", "set-option", "-t", candidate, "history-limit", "20000",
				// tmux before 3.3 has no allow-passthrough; -q prevents aborting the chain.
				";", "set-option", "-q", "-w", "-t", candidate, "allow-passthrough", "on",
				";", "set-hook", "-t", candidate, "pane-died", hook,
			).Run()
			attachCmd := m.tmuxCmd("attach-session", "-t", candidate)
			attachCmd.Dir = localDir
			attachCmd.Env = env
			if p, aerr := startPTY(attachCmd, ws); aerr == nil {
				proc, tmuxSession, tmuxExitFile = p, candidate, exitFile
			} else {
				_ = m.tmuxCmd("kill-session", "-t", candidate).Run()
			}
		}
	}

	if proc == nil {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = localDir
		cmd.Env = env
		if proc, err = startPTY(cmd, ws); err != nil {
			return nil, err
		}
	}

	now := time.Now()
	t := &Terminal{
		id:           id,
		workspace:    spec.Workspace,
		agent:        spec.Agent.GetId(),
		session:      spec.Session,
		nativeMode:   spec.NativeMode,
		script:       spec.Script.GetId(),
		shell:        shellID,
		docked:       spec.Docked,
		tmuxSession:  tmuxSession,
		tmuxExitFile: tmuxExitFile,
		resizeTmux:   m.resizeTmuxWindow,
		title:        title,
		created:      now,
		dir:          localDir,
		proc:         proc,
		spoke:        make(chan struct{}),
		done:         make(chan struct{}),
		viewers:      make(map[chan []byte]struct{}),
		lastCols:     ws.Cols,
		lastRows:     ws.Rows,
		osc:          newOSCScanner(),
		onStatus:     m.publishTerminal,
	}
	if tmuxSession != "" && m.store != nil {
		if perr := m.store.PutTerminal(store.StoredTerminal{
			ID:          id,
			Workspace:   spec.Workspace,
			Dir:         localDir,
			Title:       title,
			Agent:       t.agent,
			Session:     t.session,
			Script:      t.script,
			Shell:       t.shell,
			TmuxSession: tmuxSession,
			CreateTime:  now.UnixNano(),
			Docked:      t.docked,
		}); perr != nil {
			slog.Warn("persist tmux terminal metadata", "id", id, "err", perr)
		}
	}

	m.mu.Lock()
	m.terms[t.id] = t
	m.mu.Unlock()
	go m.run(t)

	if initialCmd != "" {
		// Typed before the shell's prompt, the line would be echoed by the
		// tty and again by the shell's line editor. The shell runs it and
		// stays when it ends. A write fails only once the terminal is gone,
		// which run reports. Enter is a carriage return, as a terminal
		// sends it: a Unix tty turns it into a newline, a Windows console
		// takes nothing else.
		go func() {
			select {
			case <-t.spoke:
				t.Write([]byte(initialCmd + "\r"))
			case <-t.done:
			}
		}()
	}
	snapshot := t.proto()
	m.publish(&nodev1.Event{Kind: &nodev1.Event_Terminal{Terminal: &nodev1.TerminalChanged{Terminal: snapshot}}})
	return snapshot, nil
}

func (m *Manager) publishTerminal(t *Terminal) {
	m.mu.Lock()
	_, listed := m.terms[t.id]
	m.mu.Unlock()
	if listed {
		m.publish(&nodev1.Event{Kind: &nodev1.Event_Terminal{Terminal: &nodev1.TerminalChanged{Terminal: t.proto()}}})
	}
}

// Rename gives the terminal a title.
func (m *Manager) Rename(name, title string) (*nodev1.Terminal, error) {
	if title == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("The terminal name can't be empty"))
	}
	t, err := m.Get(name)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.title = title
	tmux := t.tmuxSession
	t.mu.Unlock()
	if tmux != "" && m.store != nil {
		_ = m.store.PutTerminal(store.StoredTerminal{
			ID:          t.id,
			Workspace:   t.workspace,
			Dir:         t.dir,
			Title:       title,
			Agent:       t.agent,
			Session:     t.session,
			Script:      t.script,
			Shell:       t.shell,
			TmuxSession: tmux,
			CreateTime:  t.created.UnixNano(),
			Docked:      t.docked,
		})
	}
	snapshot := t.proto()
	m.publish(&nodev1.Event{Kind: &nodev1.Event_Terminal{Terminal: &nodev1.TerminalChanged{Terminal: snapshot}}})
	return snapshot, nil
}

// run copies the shell's output to the terminal until the shell and every
// process holding the terminal are gone.
func (m *Manager) run(t *Terminal) {
	buf := make([]byte, 32<<10)
	spoke := t.spoke
	for {
		n, err := t.proc.Read(buf)
		if n > 0 {
			t.emit(bytes.Clone(buf[:n]))
			if spoke != nil {
				close(spoke)
				spoke = nil
			}
		}
		if err != nil {
			break
		}
	}
	exitCode := int32(t.proc.Wait())
	t.proc.Close()
	if t.tmuxExitFile != "" {
		if raw, err := os.ReadFile(t.tmuxExitFile); err == nil {
			if code, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil {
				exitCode = int32(code)
			}
			_ = os.Remove(t.tmuxExitFile)
		}
	}
	t.mu.Lock()
	t.exited, t.exitCode = true, exitCode
	t.busy = false
	for v := range t.viewers {
		close(v)
	}
	clear(t.viewers)
	tmux := t.tmuxSession
	t.mu.Unlock()
	close(t.done)
	m.mu.Lock()
	_, listed := m.terms[t.id]
	m.mu.Unlock()
	if listed {
		// If the tmux session itself ended naturally, prune it from persistence.
		if tmux != "" && m.store != nil && !m.tmuxHasSession(tmux) {
			_ = m.store.DeleteTerminal(t.id)
		}
		m.publish(&nodev1.Event{Kind: &nodev1.Event_Terminal{Terminal: &nodev1.TerminalChanged{Terminal: t.proto()}}})
	}
}

func (t *Terminal) emit(chunk []byte) {
	statusChanged := false
	t.mu.Lock()
	t.output = append(t.output, chunk...)
	if over := len(t.output) - scrollback; over > 0 {
		// Start the kept output on a line, not inside an escape sequence.
		if i := bytes.IndexByte(t.output[over:], '\n'); i >= 0 {
			over += i + 1
		}
		t.output = t.output[over:]
	}
	if t.osc != nil {
		upd := t.osc.Feed(chunk)
		if upd.hasAttention && (t.attention != upd.attention || t.attentionReason != upd.reason) {
			t.attention = upd.attention
			t.attentionReason = upd.reason
			statusChanged = true
		}
		if upd.hasBusy && t.busy != upd.busy {
			t.busy = upd.busy
			statusChanged = true
		}
	}
	for v := range t.viewers {
		select {
		case v <- chunk:
		default:
			close(v)
			delete(t.viewers, v)
		}
	}
	t.mu.Unlock()
	if statusChanged && t.onStatus != nil {
		t.onStatus(t)
	}
}

// Attach returns the recent output and a channel of what follows. The
// channel closes when the shell exits, or early when the caller falls too
// far behind; Exited tells which.
func (t *Terminal) Attach() (snapshot []byte, out <-chan []byte, detach func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := make(chan []byte, viewerBacklog)
	if t.exited {
		close(v)
	} else {
		t.viewers[v] = struct{}{}
	}
	return bytes.Clone(t.output), v, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if _, ok := t.viewers[v]; ok {
			delete(t.viewers, v)
			close(v)
		}
	}
}

// Done closes when the terminal exits.
func (t *Terminal) Done() <-chan struct{} { return t.done }

// Exited reports whether the shell exited, and its exit code.
// Workspace is the name of the workspace the terminal was opened in.
func (t *Terminal) Workspace() string { return t.workspace }

func (t *Terminal) Exited() (bool, int32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.exited, t.exitCode
}

func (t *Terminal) Write(input []byte) error {
	if len(input) > 0 {
		t.mu.Lock()
		clearAttention := t.attention
		if clearAttention {
			t.attention = false
			t.attentionReason = ""
		}
		t.mu.Unlock()
		if clearAttention && t.onStatus != nil {
			t.onStatus(t)
		}
	}
	_, err := t.proc.Write(input)
	return err
}

func (t *Terminal) Resize(size *nodev1.TerminalSize) error {
	ws := winsize(size)
	t.mu.Lock()
	same := t.lastCols == ws.Cols && t.lastRows == ws.Rows
	t.lastCols, t.lastRows = ws.Cols, ws.Rows
	t.mu.Unlock()
	err := t.proc.Resize(ws)
	if !same && t.tmuxSession != "" && t.resizeTmux != nil {
		t.resizeTmux(t.tmuxSession, ws)
	}
	return err
}

func (t *Terminal) proto() *nodev1.Terminal {
	t.mu.Lock()
	defer t.mu.Unlock()
	state := nodev1.TerminalState_TERMINAL_STATE_RUNNING
	if t.exited {
		state = nodev1.TerminalState_TERMINAL_STATE_EXITED
	}
	return &nodev1.Terminal{
		Name:            "terminals/" + t.id,
		Workspace:       t.workspace,
		Agent:           t.agent,
		Session:         t.session,
		NativeMode:      t.nativeMode,
		Title:           t.title,
		State:           state,
		ExitCode:        t.exitCode,
		CreateTime:      timestamppb.New(t.created),
		Script:          t.script,
		Shell:           t.shell,
		Docked:          t.docked,
		Persistent:      t.tmuxSession != "",
		Attention:       t.attention,
		AttentionReason: t.attentionReason,
		Busy:            t.busy,
	}
}

func (m *Manager) Get(name string) (*Terminal, error) {
	id, ok := ids.ID("terminals", name)
	if !ok {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not a terminal name", name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.terms[id]
	if !ok {
		return nil, connect.Errorf(connect.CodeNotFound, "%s not found", name)
	}
	return t, nil
}

// List returns the terminals, oldest first.
func (m *Manager) List() []*nodev1.Terminal {
	m.mu.Lock()
	terms := make([]*Terminal, 0, len(m.terms))
	for _, t := range m.terms {
		terms = append(terms, t)
	}
	m.mu.Unlock()
	slices.SortFunc(terms, func(a, b *Terminal) int { return a.created.Compare(b.created) })
	out := make([]*nodev1.Terminal, 0, len(terms))
	for _, t := range terms {
		out = append(out, t.proto())
	}
	return out
}

// InWorkspace tells whether any terminal runs in the workspace.
func (m *Manager) InWorkspace(workspace string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.terms {
		if t.workspace == workspace {
			return true
		}
	}
	return false
}

// Kill hangs up the terminal's processes (including any persistent tmux
// session), kills those that linger, and forgets the terminal.
func (m *Manager) Kill(name string) error {
	t, err := m.Get(name)
	if err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.terms, t.id)
	m.mu.Unlock()
	if t.tmuxSession != "" && m.tmuxBin != "" {
		_ = m.tmuxCmd("kill-session", "-t", t.tmuxSession).Run()
	}
	if t.tmuxExitFile != "" {
		_ = os.Remove(t.tmuxExitFile)
	}
	if m.store != nil {
		_ = m.store.DeleteTerminal(t.id)
	}
	t.hangUp()
	m.publish(&nodev1.Event{Kind: &nodev1.Event_TerminalRemoved{TerminalRemoved: &nodev1.TerminalRemoved{Name: name}}})
	return nil
}

func (t *Terminal) hangUp() {
	if !t.proc.HangUp() {
		select {
		case <-t.done:
			return
		case <-time.After(killGrace):
			t.proc.Kill()
		}
	}
	// A process that left the group may hold the terminal open for good, so
	// it is waited for only so long, as exec.Cmd.WaitDelay does for pipes.
	select {
	case <-t.done:
	case <-time.After(killGrace):
	}
}

// detachTmux disconnects the attach-session client PTY without killing the
// underlying tmux session so persistent shells survive daemon hot-upgrades.
func (m *Manager) detachTmux(t *Terminal) {
	if m.tmuxBin != "" && t.tmuxSession != "" {
		_ = m.tmuxCmd("detach-client", "-s", t.tmuxSession).Run()
	}
	t.hangUp()
}

func shellQuoteSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// Close detaches persistent tmux terminals (keeping them alive across upgrades)
// and kills non-persistent direct-PTY terminals.
func (m *Manager) Close() {
	m.mu.Lock()
	terms := make([]*Terminal, 0, len(m.terms))
	for _, t := range m.terms {
		terms = append(terms, t)
	}
	clear(m.terms)
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, t := range terms {
		if t.tmuxSession != "" {
			wg.Go(func() { m.detachTmux(t) })
		} else {
			wg.Go(t.hangUp)
		}
	}
	wg.Wait()
}

// size is a terminal's size in characters.
type size struct{ Cols, Rows uint16 }

func winsize(s *nodev1.TerminalSize) size {
	return size{Cols: uint16(cmp.Or(s.GetCols(), 80)), Rows: uint16(cmp.Or(s.GetRows(), 24))}
}

// ptyProcess is a program on a pseudo-terminal: a pty on Unix, a ConPTY
// pseudo console on Windows.
type ptyProcess interface {
	// Read returns the terminal's output, and io.EOF once the program and
	// every process holding the terminal are gone.
	Read(p []byte) (int, error)
	// Write types into the terminal.
	Write(p []byte) (int, error)
	// Close releases the terminal once Wait returned.
	Close() error
	Resize(size) error
	// HangUp tells the program its terminal is gone, as closing a
	// terminal window does, and reports whether it had already exited.
	HangUp() bool
	// Kill ends the program and the processes it started.
	Kill()
	// Wait waits for the program to exit and returns its exit code.
	Wait() int
}
