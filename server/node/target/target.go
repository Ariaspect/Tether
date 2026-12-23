// Package target is where a workspace's files and commands live. An agent
// may run on the hub while its target is another machine: the target runs
// the agent's commands and holds the files it reads and writes.
//
// Paths given to a target are absolute and in the target's own form; a
// remote target over ssh takes POSIX paths.
package target

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"strings"

	"github.com/kheesu/tether/server/hub/sshx"
)

// Target runs commands and serves files on one machine.
type Target interface {
	// ID names the target: "local", "ssh:<host>", or "node:<id>".
	ID() string
	// Start runs spec.Argv and returns once it is running.
	Start(ctx context.Context, spec ExecSpec) (Proc, error)
	FS() FS
	// OpenRoot opens the directory dir, see Root.
	OpenRoot(dir string) (Root, error)
	// Close releases connections; a closed target may not be used again.
	Close() error
}

// ExecSpec is a command for a target to run.
type ExecSpec struct {
	// Owner opts a non-interactive MCP shell into node-managed recovery.
	Owner string
	// Argv is the program and its arguments; Argv[0] is looked up in PATH.
	Argv []string
	// Dir is the working directory; empty means the target's default (the
	// login directory for ssh).
	Dir string
	// Env are KEY=VALUE pairs added to the target's environment.
	Env []string
	// Stdin, Stdout and Stderr are as for exec.Cmd; nil means none.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Proc is a running command and every process it started.
type Proc interface {
	// Wait waits for the command to exit. A non-zero exit is an error for
	// which ExitCode tells the status.
	Wait() error
	// Terminate asks the whole process group to stop; Kill makes it.
	Terminate() error
	Kill() error
}

// FS is a target's file system.
type FS interface {
	// Stat follows symbolic links; Lstat does not.
	Stat(ctx context.Context, name string) (fs.FileInfo, error)
	Lstat(ctx context.Context, name string) (fs.FileInfo, error)
	// ReadDir lists a directory, sorted by name.
	ReadDir(ctx context.Context, name string) ([]fs.FileInfo, error)
	// ReadFile reads a file of at most limit bytes; a larger one is
	// ErrTooLarge. limit <= 0 means no limit.
	ReadFile(ctx context.Context, name string, limit int64) ([]byte, error)
	// WriteFile replaces name atomically (a temporary file renamed over
	// it). An existing file keeps its mode; a new one gets perm.
	WriteFile(ctx context.Context, name string, data []byte, perm fs.FileMode) error
	MkdirAll(ctx context.Context, name string, perm fs.FileMode) error
	// Open opens a file to read.
	Open(ctx context.Context, name string) (File, error)
	// Remove removes a file or an empty directory; RemoveAll removes name
	// and what it holds, and is nil when name is not there.
	Remove(ctx context.Context, name string) error
	RemoveAll(ctx context.Context, name string) error
	// MkdirTemp makes a new directory, only for the user, in the target's
	// directory for temporary files; its name starts with prefix.
	MkdirTemp(ctx context.Context, prefix string) (string, error)
	// Rename replaces newname if it exists.
	Rename(ctx context.Context, oldname, newname string) error
	// Home is the home directory of the user the target runs as.
	Home(ctx context.Context) (string, error)
}

// File is an open file of a target.
type File interface {
	io.Reader
	io.ReaderAt
	io.Seeker
	io.Closer
	Stat() (fs.FileInfo, error)
}

type ctxKey struct{}

// WithContext gives ctx the target that the commands and files of a request
// are on; FromContext takes it back, Local when there is none.
func WithContext(ctx context.Context, t Target) context.Context {
	return context.WithValue(ctx, ctxKey{}, t)
}

func FromContext(ctx context.Context) Target {
	if t, ok := ctx.Value(ctxKey{}).(Target); ok {
		return t
	}
	return Local{}
}

var ErrOutcomeUnknown = errors.New("connection lost, outcome unknown. Verify remote state before retrying")

// ErrTooLarge is a file over ReadFile's limit.
var ErrTooLarge = errors.New("file is too large")

// ExitCode is the exit status a Proc's Wait error carries, 0 for nil, and -1
// when the command did not exit by itself (it failed to start, was killed,
// or the connection to the target broke).
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var remote remoteExit
	if errors.As(err, &remote) {
		return int(remote)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// Result is what Run collects.
type Result struct {
	Stdout, Stderr []byte
	// Code is the exit status, see ExitCode.
	Code int
}

// Run runs spec to its end and collects its output; spec's Stdout and
// Stderr are replaced. The error is nil when the command ran and exited,
// whatever its status, unless ctx ended first.
func Run(ctx context.Context, t Target, spec ExecSpec) (Result, error) {
	var stdout, stderr bytes.Buffer
	spec.Stdout, spec.Stderr = &stdout, &stderr
	p, err := t.Start(ctx, spec)
	if err != nil {
		return Result{}, err
	}
	err = p.Wait()
	r := Result{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Code: ExitCode(err)}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	if r.Code >= 0 {
		err = nil
	}
	return r, err
}

// Open returns the target id names: "" or "local", or "ssh:<host>" reached
// with client.
func Open(id string, client *sshx.Client) (Target, error) {
	switch {
	case id == "" || id == "local":
		return Local{}, nil
	case strings.HasPrefix(id, "ssh:") && len(id) > len("ssh:"):
		return NewSSH(client, strings.TrimPrefix(id, "ssh:")), nil
	}
	return nil, fmt.Errorf("unknown target %q", id)
}

// SplitRemote reads a location on an ssh host as host:path, where path may
// be empty, "~", "~/…" or absolute. ok is false for a local path, including
// a Windows one such as C:/x.
func SplitRemote(s string) (host, rest string, ok bool) {
	host, rest, found := strings.Cut(s, ":")
	if !found || len(host) < 2 || strings.ContainsAny(host, "/\\ ") {
		return "", "", false
	}
	if rest != "" && rest != "~" && !strings.HasPrefix(rest, "~/") && !strings.HasPrefix(rest, "/") {
		return "", "", false
	}
	return host, rest, true
}

// SplitLocation reads a workspace location given as host:/abs/path, as scp
// does, into the target "ssh:host" and the path. ok is false for anything
// else, such as a plain or Windows path.
func SplitLocation(s string) (id, dir string, ok bool) {
	host, dir, found := strings.Cut(s, ":")
	if !found || len(host) < 2 || !strings.HasPrefix(dir, "/") || strings.ContainsAny(host, "/\\ ") {
		return "", "", false
	}
	return "ssh:" + host, dir, true
}
