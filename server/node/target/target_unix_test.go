//go:build !windows

package target_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	rpc "github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/hub/sshx"
	"github.com/kheesu/tether/server/internal/sshdtest"
	"github.com/kheesu/tether/server/node/target"
)

func targets(t *testing.T) map[string]func(t *testing.T) target.Target {
	return map[string]func(t *testing.T) target.Target{
		"node":  testNodeTarget,
		"local": func(t *testing.T) target.Target { return target.Local{} },
		"ssh": func(t *testing.T) target.Target {
			cfg := sshdtest.Start(t, "", t.TempDir())
			tg := target.NewSSH(&sshx.Client{ConfigFile: cfg, ControlDir: t.TempDir()}, sshdtest.Alias)
			t.Cleanup(func() {
				tg.Close()
				tg.SSH.CloseMaster(sshdtest.Alias)
			})
			return tg
		},
	}
}

func TestTargets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX commands")
	}
	for name, open := range targets(t) {
		t.Run(name, func(t *testing.T) {
			tg := open(t)
			t.Run("run", func(t *testing.T) { testRun(t, tg) })
			t.Run("kill", func(t *testing.T) { testKill(t, tg) })
			t.Run("cancel", func(t *testing.T) { testCancel(t, tg) })
			t.Run("fs", func(t *testing.T) { testFS(t, tg) })
		})
	}
}

func testRun(t *testing.T, tg target.Target) {
	ctx := context.Background()
	dir := t.TempDir()
	r, err := target.Run(ctx, tg, target.ExecSpec{
		Argv:  []string{"sh", "-c", `pwd; echo "$GREETING"; cat; echo oops >&2; exit 3`},
		Dir:   dir,
		Env:   []string{"GREETING=it's a test"},
		Stdin: strings.NewReader("from stdin\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := dir + "\nit's a test\nfrom stdin\n"
	if string(r.Stdout) != want || string(r.Stderr) != "oops\n" || r.Code != 3 {
		t.Fatalf("stdout %q stderr %q code %d", r.Stdout, r.Stderr, r.Code)
	}
	r, err = target.Run(ctx, tg, target.ExecSpec{Argv: []string{"true"}, Dir: filepath.Join(dir, "missing")})
	if err == nil && r.Code == 0 { // local fails to start, ssh exits 126
		t.Fatal("ran in a missing directory")
	}
}

// startSleeper starts a command whose child outlives it unless the whole
// group ends, and returns the child's pid. The ssh target is this machine,
// so the pid can be checked here.
func startSleeper(t *testing.T, ctx context.Context, tg target.Target) (target.Proc, int) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	var out bytes.Buffer
	p, err := tg.Start(ctx, target.ExecSpec{
		Argv:   []string{"sh", "-c", `sleep 300 & echo $! > "$1"; echo started; wait`, "sh", pidFile},
		Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(pidFile)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			return p, pid
		}
		if time.Now().After(deadline) {
			t.Fatal("sleeper did not start")
		}
	}
}

func waitGone(t *testing.T, pid int) {
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		// A zombie child of an exited parent is reaped by init soon.
		if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil && strings.Contains(string(data), ") Z ") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d still runs", pid)
		}
	}
}

func testKill(t *testing.T, tg target.Target) {
	p, child := startSleeper(t, context.Background(), tg)
	if err := p.Terminate(); err != nil {
		t.Fatal(err)
	}
	if code := target.ExitCode(p.Wait()); code == 0 {
		t.Fatalf("exit %d after terminate", code)
	}
	waitGone(t, child)
}

func testCancel(t *testing.T, tg target.Target) {
	ctx, cancel := context.WithCancel(context.Background())
	p, child := startSleeper(t, ctx, tg)
	cancel()
	done := make(chan error, 1)
	go func() { done <- p.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("canceled command still runs")
	}
	waitGone(t, child)
}

func testFS(t *testing.T, tg target.Target) {
	ctx := context.Background()
	f := tg.FS()
	dir := filepath.Join(t.TempDir(), "a", "b")
	if err := f.MkdirAll(ctx, dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.MkdirAll(ctx, dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if info, err := f.Stat(ctx, dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o755 {
		t.Fatalf("dir %v %v", info, err)
	}
	name := filepath.Join(dir, "x.sh")
	if _, err := f.Stat(ctx, name); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat missing: %v", err)
	}
	if _, err := f.ReadFile(ctx, name, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read missing: %v", err)
	}
	if err := f.WriteFile(ctx, name, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A rewrite keeps the file's mode.
	if err := f.WriteFile(ctx, name, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := f.Stat(ctx, name); err != nil || info.Mode().Perm() != 0o755 || info.Size() != 4 {
		t.Fatalf("file %v %v", info, err)
	}
	if data, err := f.ReadFile(ctx, name, 4); err != nil || string(data) != "two\n" {
		t.Fatalf("read %q %v", data, err)
	}
	if _, err := f.ReadFile(ctx, name, 3); !errors.Is(err, target.ErrTooLarge) {
		t.Fatalf("limit: %v", err)
	}
	other := filepath.Join(dir, "a.txt")
	if err := f.WriteFile(ctx, other, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	infos, err := f.ReadDir(ctx, dir)
	if err != nil || len(infos) != 2 || infos[0].Name() != "a.txt" || infos[1].Name() != "x.sh" {
		t.Fatalf("readdir %v %v", infos, err)
	}
	if err := f.Rename(ctx, other, name); err != nil {
		t.Fatal(err)
	}
	if data, _ := f.ReadFile(ctx, name, 0); string(data) != "a" {
		t.Fatalf("after rename %q", data)
	}
	if err := os.Symlink("x.sh", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if info, err := f.Lstat(ctx, filepath.Join(dir, "link")); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("lstat %v %v", info, err)
	}
	for _, n := range []string{filepath.Join(dir, "link"), name, dir} {
		if err := f.Remove(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Stat(ctx, dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("removed dir: %v", err)
	}
}

// TestSSHReconnect checks that file operations survive the sftp session
// dying, as when the target sleeps and wakes.
func TestSSHReconnect(t *testing.T) {
	tg := targets(t)["ssh"](t).(*target.SSH)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := tg.FS().ReadDir(ctx, dir); err != nil {
		t.Fatal(err)
	}
	tg.SSH.CloseMaster(sshdtest.Alias) // ends every session over the master
	time.Sleep(200 * time.Millisecond)
	if _, err := tg.FS().ReadDir(ctx, dir); err != nil {
		t.Fatalf("after reconnect: %v", err)
	}
}

// TestSSHHost runs a short check against a real machine:
// TETHER_TEST_TARGET_HOST=<ssh host> [TETHER_TEST_SSH_CONFIG=<file>].
func TestSSHHost(t *testing.T) {
	host := os.Getenv("TETHER_TEST_TARGET_HOST")
	if host == "" {
		t.Skip("set TETHER_TEST_TARGET_HOST to check a real machine")
	}
	tg := target.NewSSH(&sshx.Client{ConfigFile: os.Getenv("TETHER_TEST_SSH_CONFIG"), ControlDir: t.TempDir()}, host)
	defer tg.Close()
	ctx := context.Background()
	r, err := target.Run(ctx, tg, target.ExecSpec{Argv: []string{"mktemp", "-d"}})
	if err != nil || r.Code != 0 {
		t.Fatalf("mktemp: %v %q", err, r.Stderr)
	}
	dir := strings.TrimSpace(string(r.Stdout))
	defer target.Run(ctx, tg, target.ExecSpec{Argv: []string{"rm", "-rf", dir}})
	name := dir + "/hello.txt"
	if err := tg.FS().WriteFile(ctx, name, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err = target.Run(ctx, tg, target.ExecSpec{Argv: []string{"cat", "hello.txt"}, Dir: dir})
	if err != nil || string(r.Stdout) != "hello\n" || len(r.Stderr) != 0 {
		t.Fatalf("cat: %v stdout %q stderr %q", err, r.Stdout, r.Stderr)
	}
}

func testNodeTarget(t *testing.T) target.Target {
	socket := filepath.Join(t.TempDir(), "t.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server := connect.NewServer()
	rpc.RegisterTargetServiceHandler(server, target.Service{})
	connecthttp.Mount(mux, server)
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	h := &http.Server{Protocols: protocols, Handler: http.StripPrefix("/test", mux)}
	go h.Serve(l)
	t.Cleanup(func() { h.Close() })
	n, err := target.OpenNode("node:test", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Close() })
	return n
}

func TestRelayRandomAccess(t *testing.T) {
	n := testNodeTarget(t)
	dir, err := n.FS().MkdirTemp(t.Context(), "relay-")
	if err != nil {
		t.Fatal(err)
	}
	defer n.FS().RemoveAll(t.Context(), dir)
	root, err := n.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err = root.Open("../outside"); err == nil {
		t.Fatal("root accepted parent traversal")
	}
	data := bytes.Repeat([]byte("abc"), 2<<20)
	if err = n.FS().WriteFile(t.Context(), filepath.Join(dir, "large"), data, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := root.Open("large")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	b := make([]byte, 65538)
	if _, err = file.ReadAt(b, 65535); err != nil || !bytes.Equal(b, data[:len(b)]) {
		t.Fatalf("range read %v", err)
	}
}
