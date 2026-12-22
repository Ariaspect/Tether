// Package proc runs an agent CLI that speaks newline-delimited JSON over stdio.
package proc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kheesu/tether/server/internal/sysproc"

	"github.com/kheesu/tether/server/internal/l10n"
)

const (
	stderrTail   = 8 << 10
	closeTimeout = 3 * time.Second
)

// Process is a running CLI. Writes may come from any goroutine; stdout is
// read by one goroutine through ReadLines.
type Process struct {
	name   string
	group  *sysproc.Group
	stdout *bufio.Reader

	writeMu sync.Mutex
	stdin   io.WriteCloser

	stderr *tail
	exited chan struct{}
	err    error
}

// Start launches name with args in dir, in its own process group so Close
// also stops the tools the agent spawned.
func Start(dir, name string, args ...string) (*Process, error) {
	return StartWithEnv(dir, nil, name, args...)
}

// StartWithEnv is Start with extra KEY=VALUE environment entries appended to
// the current process environment. An entry prefixed with "-" (e.g. "-FOO")
// removes that variable from the child environment. On Windows the
// process and those it starts run in a job (sysproc.Start).
func StartWithEnv(dir string, extraEnv []string, name string, args ...string) (*Process, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		scrub := make(map[string]bool)
		var add []string
		for _, kv := range extraEnv {
			if k, ok := strings.CutPrefix(kv, "-"); ok && k != "" {
				scrub[envKey(k)] = true
				continue
			}
			if k, _, ok := strings.Cut(kv, "="); ok {
				scrub[envKey(k)] = true
			}
			add = append(add, kv)
		}
		base := os.Environ()
		env := make([]string, 0, len(base)+len(add))
		for _, kv := range base {
			if k, _, ok := strings.Cut(kv, "="); ok && scrub[envKey(k)] {
				continue
			}
			env = append(env, kv)
		}
		cmd.Env = append(env, add...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &Process{
		name:   name,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 64<<10),
		stderr: &tail{max: stderrTail},
		exited: make(chan struct{}),
	}
	cmd.Stderr = p.stderr
	if p.group, err = sysproc.Start(cmd); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	go p.wait()
	return p, nil
}

func (p *Process) wait() {
	err := p.group.Wait()
	if err != nil {
		err = fmt.Errorf("%s exited: %w%s", p.name, err, p.stderr.suffix())
	}
	p.err = err
	close(p.exited)
}

// WriteJSON sends v as one line.
func (p *Process) WriteJSON(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(append(line, '\n'))
	return err
}

// ReadLines calls fn with every stdout line until stdout closes or fn fails.
func (p *Process) ReadLines(fn func(line []byte) error) error {
	for {
		line, err := p.stdout.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			if ferr := fn(line); ferr != nil {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Wait blocks until the process exits and returns why, including the tail
// of its stderr when it failed.
func (p *Process) Wait() error {
	<-p.exited
	return p.err
}

// Exited is closed once the process has exited.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// Terminate stops an agent that listens on a socket and ignores stdin EOF.
func (p *Process) Terminate() {
	select {
	case <-p.exited:
		return
	default:
		p.group.Terminate()
		p.Close()
	}
}

// Close ends stdin so the CLI can exit on its own, then kills the process
// group if it is still running after a grace period.
func (p *Process) Close() error {
	p.writeMu.Lock()
	p.stdin.Close()
	p.writeMu.Unlock()
	select {
	case <-p.exited:
	case <-time.After(closeTimeout):
		p.group.Kill()
		<-p.exited
	}
	return nil
}

// Version runs `name --version` and returns its first output line.
func Version(ctx context.Context, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, "--version").Output()
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.ToValidUTF8(first, "\uFFFD"), nil
}

// Unavailable says, for people, why the CLI name cannot run.
func Unavailable(name string, err error) string {
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Sprintf(l10n.T("%s isn't installed (not found on PATH)"), name)
	}
	return fmt.Sprintf(l10n.T("Can't run %s: %v"), name, err)
}

// tail keeps the last max bytes written to it.
type tail struct {
	max int
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(b), nil
}

// suffix is the kept stderr for an error message. It is made UTF-8: the
// CLI may write a legacy code page, and the cut to max bytes may split a
// character.
func (t *tail) suffix() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := strings.ToValidUTF8(strings.TrimSpace(string(t.buf)), "\uFFFD")
	if s == "" {
		return ""
	}
	return ": " + s
}

// envKey is the name of an environment variable as the system compares it:
// on Windows, ignoring case (Path is PATH).
func envKey(k string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(k)
	}
	return k
}
