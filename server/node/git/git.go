// Package git reads the git work tree a directory lies in, through the git
// CLI.
package git

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"math"
	"path"
	"path/filepath"
	"strings"

	"connectrpc.com/connect/v2"

	"github.com/kheesu/tether/server/node/target"

	"github.com/kheesu/tether/server/internal/l10n"
)

// emptyTree is git's tree without files, which HEAD stands for before the
// first commit.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// run runs git in dir. It takes no optional locks, so reading a status never
// makes an agent's own git command fail on index.lock. Pathspecs are
// literal: a path is a path, never a pattern.
func run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return runCapped(ctx, dir, math.MaxInt, args...)
}

// runCapped is run keeping at most n bytes of git's output: git is stopped
// past them, which is no failure.
func runCapped(ctx context.Context, dir string, n int, args ...string) ([]byte, error) {
	return runEnv(ctx, dir, nil, n, args...)
}

// runEnv is runCapped with more environment, like another index file.
func runEnv(ctx context.Context, dir string, env []string, n int, args ...string) ([]byte, error) {
	out := &capped{n: n}
	var stderr bytes.Buffer
	err := runGit(ctx, target.ExecSpec{
		Argv:   append([]string{"git", "-c", "core.quotepath=false", "-c", "color.ui=false"}, args...),
		Dir:    dir,
		Env:    append([]string{"GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1", "LC_ALL=C"}, env...),
		Stdout: out,
		Stderr: &stderr,
	})
	if err != nil && !out.full {
		// git quotes paths and refs as given, in whatever encoding they have.
		msg := strings.ToValidUTF8(strings.TrimSpace(stderr.String()), "\uFFFD")
		return out.Bytes(), connect.NewError(connect.CodeFailedPrecondition, cmp.Or(msg, err.Error())).WithCause(err)
	}
	return out.Bytes(), nil
}

// runGit runs spec on the target of ctx (this machine unless
// target.WithContext named another) and waits for it.
func runGit(ctx context.Context, spec target.ExecSpec) error {
	p, err := target.FromContext(ctx).Start(ctx, spec)
	if err != nil {
		return err
	}
	return p.Wait()
}

// capped keeps the first n bytes written to it and fails past them.
type capped struct {
	bytes.Buffer
	n    int
	full bool
}

var errFull = errors.New(l10n.T("git's output is too long"))

func (c *capped) Write(b []byte) (int, error) {
	if room := c.n - c.Len(); len(b) > room {
		c.full = true
		c.Buffer.Write(b[:room])
		return room, errFull
	}
	return c.Buffer.Write(b)
}

// exitCode is the exit status of the git that failed with err, or -1.
func exitCode(err error) int { return target.ExitCode(err) }

// workTree is the work tree a directory lies in.
type workTree struct {
	// root is the top of the work tree; prefix the directory relative to it,
	// "" or ending in "/".
	root, prefix string
	// index is the path of the work tree's index file.
	index string
	// head is HEAD's abbreviated commit, "" before the first commit.
	head string
}

// base is what HEAD stands for in a diff.
func (t workTree) base() string {
	if t.head == "" {
		return emptyTree
	}
	return "HEAD"
}

// Root is the top of the work tree dir lies in.
func Root(ctx context.Context, dir string) (string, error) {
	t, ok, err := find(ctx, dir)
	if err == nil && !ok {
		err = connect.Errorf(connect.CodeFailedPrecondition, l10n.T("%s isn't in a git work tree"), dir)
	}
	return t.root, err
}

// find finds the work tree dir lies in; ok is false when there is none.
func find(ctx context.Context, dir string) (t workTree, ok bool, err error) {
	out, err := run(ctx, dir, "rev-parse", "--show-toplevel", "--show-prefix", "--git-path", "index", "--verify", "-q", "--short", "HEAD")
	switch exitCode(err) {
	case 128:
		return t, false, nil
	case 1:
		// HEAD names no commit yet.
		err = nil
	}
	if err != nil {
		return t, false, err
	}
	lines := strings.Split(string(out), "\n")
	// --git-path answers relative to dir unless the path lies elsewhere.
	index := lines[2]
	if !pathsOf(ctx).IsAbs(index) {
		index = pathsOf(ctx).Join(dir, index)
	}
	return workTree{root: lines[0], prefix: lines[1], index: index, head: lines[3]}, true, nil
}

// paths joins and splits paths of the target ctx names: its own form on this
// machine, POSIX on a remote one.
type paths struct{ remote bool }

func pathsOf(ctx context.Context) paths {
	_, local := target.FromContext(ctx).(target.Local)
	return paths{remote: !local}
}

func (p paths) Join(elem ...string) string {
	if p.remote {
		return path.Join(elem...)
	}
	return filepath.Join(elem...)
}

func (p paths) Dir(s string) string {
	if p.remote {
		return path.Dir(s)
	}
	return filepath.Dir(s)
}

func (p paths) Base(s string) string {
	if p.remote {
		return path.Base(s)
	}
	return filepath.Base(s)
}

func (p paths) IsAbs(s string) bool {
	if p.remote {
		return path.IsAbs(s) || target.DrivePath(s)
	}
	return filepath.IsAbs(s)
}

// FromSlash turns a forward-slash path into the target's form.
func (p paths) FromSlash(s string) string {
	if p.remote {
		return s
	}
	return filepath.FromSlash(s)
}
