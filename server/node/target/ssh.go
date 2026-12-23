package target

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"

	"github.com/kheesu/tether/server/hub/sshx"
	"github.com/kheesu/tether/server/internal/l10n"
)

// SSH is a machine reached with the system's OpenSSH client; nothing needs
// to be installed there but a POSIX sh and the sftp subsystem.
//
// Commands run in a process group of their own: sshd starts the login shell
// as a session leader and the command replaces it, keeping its pid, so
// Terminate and Kill reach everything the command started.
type SSH struct {
	openFiles func() (*sftp.Client, error)
	Host      string
	SSH       *sshx.Client

	mu   sync.Mutex
	sftp *sftp.Client
	sub  *exec.Cmd // ssh -s host sftp
}

// NewSSH returns the target host, an alias or [user@]host of the ssh config.
func NewSSH(client *sshx.Client, host string) *SSH {
	if client == nil {
		client = &sshx.Client{}
	}
	return &SSH{Host: host, SSH: client}
}

func (t *SSH) ID() string { return "ssh:" + t.Host }
func (t *SSH) FS() FS     { return sshFS{t} }

func (t *SSH) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dropLocked()
	return nil
}

// pidMarker starts the line the remote shell writes to stderr, before
// anything else, with the pid of the command it becomes.
const pidMarker = "\x00tether-pid "

// remoteCommand is the line ssh hands to the remote login shell, whatever
// shell that is: it execs sh, which reports its pid and execs the command.
func remoteCommand(spec ExecSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, `printf '\000tether-pid %%s\n' "$$" >&2; `)
	if spec.Dir != "" {
		fmt.Fprintf(&b, "cd -- %s || exit 126; ", sshx.Quote(spec.Dir))
	}
	b.WriteString("exec ")
	if len(spec.Env) > 0 {
		b.WriteString("env")
		for _, kv := range spec.Env {
			b.WriteString(" " + sshx.Quote(kv))
		}
		b.WriteString(" ")
	}
	for i, a := range spec.Argv {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(sshx.Quote(a))
	}
	return "exec sh -c " + sshx.Quote(b.String())
}

// ShellCommand is the local command line that opens the remote user's login
// shell in dir, for a local pty to run. When the host has tmux, the shell
// runs in the tmux session named session, made or attached again, and the
// command connects again when the connection drops (ssh exits with 255):
// the shell and what runs in it outlive the connection. EndShell ends that
// session.
func (t *SSH) ShellCommand(dir, session string) ([]string, error) {
	line := fmt.Sprintf(`cd -- %[1]s || exit 126
if command -v tmux >/dev/null 2>&1; then exec tmux new-session -A -s %[2]s -c %[1]s \; set-option status off; fi
exec "${SHELL:-/bin/sh}" -l`, sshx.Quote(dir), sshx.Quote(session))
	argv, err := t.SSH.TTYCommand(t.Host, "exec sh -c "+sshx.Quote(line))
	if err != nil || runtime.GOOS == "windows" {
		return argv, err
	}
	// $0 is the notice, "$@" the ssh command line.
	const reconnect = `while :; do "$@"; s=$?; [ "$s" -eq 255 ] || exit "$s"; printf '\r\n[%s]\r\n' "$0"; sleep 3; done`
	return append([]string{"sh", "-c", reconnect, l10n.T("Connection lost; connecting again")}, argv...), nil
}

// EndShell ends the tmux session of ShellCommand, if there is one.
func (t *SSH) EndShell(ctx context.Context, session string) error {
	_, err := Run(ctx, t, ExecSpec{Argv: []string{"sh", "-c", `! command -v tmux >/dev/null 2>&1 || tmux kill-session -t "$1" 2>/dev/null; true`, "sh", session}})
	return err
}

func (t *SSH) Start(ctx context.Context, spec ExecSpec) (Proc, error) {
	if len(spec.Argv) == 0 {
		return nil, errors.New("no command")
	}
	// The ssh process lives as long as the command; ctx only ends it early,
	// through Kill so the remote side ends too.
	cmd, err := t.SSH.Command(context.Background(), t.Host, remoteCommand(spec))
	if err != nil {
		return nil, err
	}
	p := &sshProc{t: t, cmd: cmd, pid: make(chan int, 1), done: make(chan struct{})}
	p.stderr = &pidWriter{out: spec.Stderr, found: p.pid}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = spec.Stdin, spec.Stdout, p.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		select {
		case <-ctx.Done():
			p.Kill()
		case <-p.done:
		}
	}()
	return p, nil
}

type sshProc struct {
	t      *SSH
	cmd    *exec.Cmd
	stderr *pidWriter
	pid    chan int // receives the remote pid once

	once    sync.Once
	err     error
	done    chan struct{}
	pidOnce sync.Once
	remote  int
}

func (p *sshProc) Wait() error {
	p.once.Do(func() {
		p.err = p.cmd.Wait()
		if ExitCode(p.err) == 255 {
			p.err = ErrOutcomeUnknown
		}
		close(p.done)
	})
	return p.err
}

// remotePid waits briefly for the remote shell to report its pid; 0 when it
// has not, e.g. ssh could not connect.
func (p *sshProc) remotePid() int {
	p.pidOnce.Do(func() {
		select {
		case p.remote = <-p.pid:
		case <-p.done:
		case <-time.After(15 * time.Second):
		}
	})
	return p.remote
}

func (p *sshProc) signal(sig string) error {
	pid := p.remotePid()
	select {
	case <-p.done:
		return nil
	default:
	}
	if pid == 0 {
		return p.cmd.Process.Kill()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := p.t.SSH.Run(ctx, p.t.Host, fmt.Sprintf("kill -%s -- -%d 2>/dev/null || kill -%s %d", sig, pid, sig, pid), nil)
	return err
}

func (p *sshProc) Terminate() error { return p.signal("TERM") }

func (p *sshProc) Kill() error {
	err := p.signal("KILL")
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		// The connection may be gone; the remote side ends when sshd sees it.
		p.cmd.Process.Kill()
	}
	return err
}

// pidWriter passes stderr on after taking out the pid line.
type pidWriter struct {
	out   io.Writer
	found chan<- int
	head  []byte // stderr before the pid line, held until it ends
	seen  bool
}

func (w *pidWriter) Write(b []byte) (int, error) {
	n := len(b)
	if !w.seen {
		w.head = append(w.head, b...)
		i := bytes.Index(w.head, []byte(pidMarker))
		if i < 0 {
			// Login shells may print before the marker; keep only what
			// could be the start of it.
			if keep := len(pidMarker) + 20; len(w.head) > 4096+keep {
				w.emit(w.head[:len(w.head)-keep])
				w.head = append([]byte(nil), w.head[len(w.head)-keep:]...)
			}
			return n, nil
		}
		end := bytes.IndexByte(w.head[i:], '\n')
		if end < 0 {
			return n, nil
		}
		pid, _ := strconv.Atoi(string(w.head[i+len(pidMarker) : i+end]))
		w.seen = true
		w.found <- pid
		w.emit(w.head[:i])
		b = w.head[i+end+1:]
		w.head = nil
	}
	w.emit(b)
	return n, nil
}

func (w *pidWriter) emit(b []byte) {
	if w.out != nil && len(b) > 0 {
		w.out.Write(b)
	}
}

// client returns the sftp session, starting it if needed.
func (t *SSH) client() (*sftp.Client, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sftp != nil {
		return t.sftp, nil
	}
	if t.openFiles != nil {
		c, err := t.openFiles()
		t.sftp = c
		return c, err
	}
	cmd, err := t.SSH.Subsystem(context.Background(), t.Host, "sftp")
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	w, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	r, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c, err := sftp.NewClientPipe(r, w)
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return nil, &sshx.Error{What: "sftp " + t.Host, Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	t.sftp, t.sub = c, cmd
	return c, nil
}

func (t *SSH) dropLocked() {
	if t.sftp != nil {
		t.sftp.Close()
		if t.sub == nil {
			t.sftp = nil
			return
		}
		t.sub.Process.Kill()
		t.sub.Wait()
		t.sftp, t.sub = nil, nil
	}
}

// lost tells whether err means the sftp session broke rather than the
// operation failed.
func lost(err error) bool {
	return errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrClosed)
}

// Retry only reads on a broken SFTP connection. A mutation may already have committed.
func (t *SSH) do(op string, name string, f func(c *sftp.Client) error) error {
	for attempt := 0; ; attempt++ {
		c, err := t.client()
		if err != nil {
			return err
		}
		err = f(c)
		if err == nil {
			return nil
		}
		if lost(err) {
			t.mu.Lock()
			if t.sftp == c {
				t.dropLocked()
			}
			t.mu.Unlock()
			switch op {
			case "stat", "lstat", "open", "readdir", "getwd":
				if attempt == 0 {
					continue
				}
			default:
				return &fs.PathError{Op: op, Path: name, Err: ErrOutcomeUnknown}
			}
		}
		var pe *fs.PathError
		if errors.As(err, &pe) || errors.Is(err, ErrTooLarge) {
			return err
		}
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
}

var errNotDir = errors.New("not a directory")

type sshFS struct{ t *SSH }

func (s sshFS) Stat(_ context.Context, name string) (info fs.FileInfo, err error) {
	err = s.t.do("stat", name, func(c *sftp.Client) error { info, err = c.Stat(name); return err })
	return info, err
}

func (s sshFS) Lstat(_ context.Context, name string) (info fs.FileInfo, err error) {
	err = s.t.do("lstat", name, func(c *sftp.Client) error { info, err = c.Lstat(name); return err })
	return info, err
}

func (s sshFS) ReadDir(ctx context.Context, name string) (infos []fs.FileInfo, err error) {
	err = s.t.do("readdir", name, func(c *sftp.Client) error { infos, err = c.ReadDirContext(ctx, name); return err })
	sort.Slice(infos, func(i, j int) bool { return infos[i].Name() < infos[j].Name() })
	return infos, err
}

func (s sshFS) ReadFile(_ context.Context, name string, limit int64) (data []byte, err error) {
	err = s.t.do("open", name, func(c *sftp.Client) error {
		f, err := c.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		data, err = readLimited(f, limit)
		return err
	})
	return data, err
}

func (s sshFS) WriteFile(_ context.Context, name string, data []byte, perm fs.FileMode) error {
	return s.t.do("write", name, func(c *sftp.Client) error {
		if info, err := c.Stat(name); err == nil {
			perm = info.Mode().Perm()
		}
		var r [6]byte
		rand.Read(r[:])
		tmp := path.Join(path.Dir(name), "."+path.Base(name)+".tz"+hex.EncodeToString(r[:]))
		f, err := c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return err
		}
		defer c.Remove(tmp) // fails once renamed
		if _, err := f.Write(data); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := c.Chmod(tmp, perm); err != nil {
			return err
		}
		return c.PosixRename(tmp, name)
	})
}

func (s sshFS) MkdirAll(_ context.Context, name string, perm fs.FileMode) error {
	return s.t.do("mkdir", name, func(c *sftp.Client) error {
		if info, err := c.Stat(name); err == nil {
			if !info.IsDir() {
				return errNotDir
			}
			return nil
		}
		if err := c.MkdirAll(name); err != nil {
			return err
		}
		return c.Chmod(name, perm)
	})
}

func (s sshFS) Home(context.Context) (home string, err error) {
	err = s.t.do("getwd", "~", func(c *sftp.Client) error { home, err = c.Getwd(); return err })
	return home, err
}

func (s sshFS) Open(_ context.Context, name string) (f File, err error) {
	err = s.t.do("open", name, func(c *sftp.Client) error { f, err = c.Open(name); return err })
	return f, err
}

func (s sshFS) RemoveAll(_ context.Context, name string) error {
	return s.t.do("removeall", name, func(c *sftp.Client) error {
		if _, err := c.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return c.RemoveAll(name)
	})
}

// MkdirTemp makes the directory in /tmp: sftp cannot read $TMPDIR.
func (s sshFS) MkdirTemp(_ context.Context, prefix string) (dir string, err error) {
	var r [6]byte
	rand.Read(r[:])
	dir = "/tmp/" + prefix + hex.EncodeToString(r[:])
	err = s.t.do("mkdir", dir, func(c *sftp.Client) error {
		if err := c.Mkdir(dir); err != nil {
			return err
		}
		return c.Chmod(dir, 0o700)
	})
	return dir, err
}

func (s sshFS) Remove(_ context.Context, name string) error {
	return s.t.do("remove", name, func(c *sftp.Client) error { return c.Remove(name) })
}

func (s sshFS) Rename(_ context.Context, oldname, newname string) error {
	return s.t.do("rename", oldname, func(c *sftp.Client) error { return c.PosixRename(oldname, newname) })
}
