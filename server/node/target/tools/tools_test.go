package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kheesu/tether/server/hub/sshx"
	"github.com/kheesu/tether/server/internal/sshdtest"
	"github.com/kheesu/tether/server/node/target"
)

func call(t *testing.T, tl *Tools, name string, args any) Result {
	t.Helper()
	raw, _ := json.Marshal(args)
	return tl.Call(context.Background(), name, raw)
}

func textOf(r Result) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

func ok(t *testing.T, r Result) string {
	t.Helper()
	if r.IsError {
		t.Fatalf("tool failed: %s", textOf(r))
	}
	return textOf(r)
}

func each(t *testing.T, fn func(t *testing.T, tl *Tools, root string)) {
	open := map[string]func(t *testing.T) target.Target{
		"local": func(t *testing.T) target.Target { return target.Local{} },
		"ssh": func(t *testing.T) target.Target {
			cfg := sshdtest.Start(t, "", t.TempDir())
			tg := target.NewSSH(&sshx.Client{ConfigFile: cfg, ControlDir: t.TempDir()}, sshdtest.Alias)
			t.Cleanup(func() { tg.Close(); tg.SSH.CloseMaster(sshdtest.Alias) })
			return tg
		},
	}
	for name, o := range open {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			tl := New(o(t), root)
			t.Cleanup(tl.Close)
			fn(t, tl, root)
		})
	}
}

func TestBash(t *testing.T) {
	each(t, func(t *testing.T, tl *Tools, root string) {
		out := ok(t, call(t, tl, "Bash", map[string]any{"command": "pwd; echo err >&2"}))
		if out != root+"\nerr\n" {
			t.Fatalf("output %q", out)
		}
		r := call(t, tl, "Bash", map[string]any{"command": "echo nope; exit 4"})
		if !r.IsError || !strings.Contains(textOf(r), "nope") || !strings.Contains(textOf(r), "Exit code 4") {
			t.Fatalf("failing command: %+v", r)
		}
		r = call(t, tl, "Bash", map[string]any{"command": "sleep 30", "timeout": 300})
		if !r.IsError || !strings.Contains(textOf(r), "timed out") {
			t.Fatalf("timeout: %+v", r)
		}
		started := ok(t, call(t, tl, "Bash", map[string]any{"command": "echo one; sleep 30", "run_in_background": true}))
		id := started[strings.LastIndex(started, " ")+1:]
		var got string
		for deadline := time.Now().Add(10 * time.Second); !strings.Contains(got, "one"); time.Sleep(50 * time.Millisecond) {
			got = ok(t, call(t, tl, "BashOutput", map[string]any{"bash_id": id}))
			if time.Now().After(deadline) {
				t.Fatalf("background output %q", got)
			}
		}
		if !strings.Contains(got, "<status>running</status>") {
			t.Fatalf("status %q", got)
		}
		ok(t, call(t, tl, "KillShell", map[string]any{"shell_id": id}))
		if r := call(t, tl, "BashOutput", map[string]any{"bash_id": id}); !r.IsError {
			t.Fatal("killed shell still known")
		}
	})
}

func TestFiles(t *testing.T) {
	each(t, func(t *testing.T, tl *Tools, root string) {
		ok(t, call(t, tl, "Write", map[string]any{"file_path": "src/a.go", "content": "package a\n\nfunc A() {}\nfunc B() {}\n"}))
		out := ok(t, call(t, tl, "Read", map[string]any{"file_path": filepath.Join(root, "src/a.go"), "offset": 3, "limit": 1}))
		if out != "     3\tfunc A() {}\n" {
			t.Fatalf("read %q", out)
		}
		if r := call(t, tl, "Edit", map[string]any{"file_path": "src/a.go", "old_string": "func", "new_string": "fn"}); !r.IsError || !strings.Contains(textOf(r), "2 times") {
			t.Fatalf("ambiguous edit: %+v", r)
		}
		ok(t, call(t, tl, "Edit", map[string]any{"file_path": "src/a.go", "old_string": "func B", "new_string": "func Bee"}))
		data, _ := os.ReadFile(filepath.Join(root, "src/a.go"))
		if !strings.Contains(string(data), "func Bee() {}") {
			t.Fatalf("after edit %q", data)
		}
		if r := call(t, tl, "Read", map[string]any{"file_path": "missing"}); !r.IsError {
			t.Fatal("read a missing file")
		}
		os.WriteFile(filepath.Join(root, "pic.png"), []byte("\x89PNG\r\n\x1a\n"), 0o644)
		if r := call(t, tl, "Read", map[string]any{"file_path": "pic.png"}); r.IsError || r.Content[0].Type != "image" {
			t.Fatalf("image %+v", r)
		}
	})
}

func TestSearch(t *testing.T) {
	each(t, func(t *testing.T, tl *Tools, root string) {
		for name, content := range map[string]string{
			"a.go": "package a // Needle\n", "sub/b.go": "package b\nneedle()\n",
			"sub/c.ts": "needle\n", ".git/config": "needle\n",
		} {
			os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
			os.WriteFile(filepath.Join(root, name), []byte(content), 0o644)
		}
		got := ok(t, call(t, tl, "Glob", map[string]any{"pattern": "**/*.go"}))
		if got != filepath.Join(root, "a.go")+"\n"+filepath.Join(root, "sub/b.go") {
			t.Fatalf("glob %q", got)
		}
		got = ok(t, call(t, tl, "Glob", map[string]any{"pattern": root + "/sub/*.{ts,go}"}))
		if strings.Count(got, "\n") != 1 {
			t.Fatalf("absolute glob %q", got)
		}
		for _, rg := range []bool{true, false} {
			tl.hasRg = &rg
			got = ok(t, call(t, tl, "Grep", map[string]any{"pattern": "needle", "-i": true}))
			if !strings.HasPrefix(got, "Found 3 files") || strings.Contains(got, ".git") {
				t.Fatalf("rg=%v files %q", rg, got)
			}
			got = ok(t, call(t, tl, "Grep", map[string]any{"pattern": "needle\\(", "output_mode": "content", "glob": "*.go"}))
			if got != filepath.Join(root, "sub/b.go")+":2:needle()" {
				t.Fatalf("rg=%v content %q", rg, got)
			}
			got = ok(t, call(t, tl, "Grep", map[string]any{"pattern": "absent"}))
			if got != "No matches found" {
				t.Fatalf("rg=%v none %q", rg, got)
			}
		}
	})
}

func TestServe(t *testing.T) {
	root := t.TempDir()
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"Bash","arguments":{"command":"echo hi"}}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := New(target.Local{}, root).Serve(context.Background(), strings.NewReader(in), &out); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		id, _ := json.Marshal(m["id"])
		byID[string(id)] = m
	}
	if len(byID) != 3 {
		t.Fatalf("responses %s", out.String())
	}
	if v := byID["1"]["result"].(map[string]any)["protocolVersion"]; v != "2025-03-26" {
		t.Fatalf("version %v", v)
	}
	if n := len(byID["2"]["result"].(map[string]any)["tools"].([]any)); n != len(Names) {
		t.Fatalf("%d tools", n)
	}
	if !strings.Contains(out.String(), `"text":"hi\n"`) {
		t.Fatalf("call: %s", out.String())
	}
}

func TestGlobRegexp(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"**/*.go", "a.go", true}, {"**/*.go", "x/y/a.go", true}, {"*.go", "x/a.go", false},
		{"src/**", "src/a/b", true}, {"*.{ts,tsx}", "a.tsx", true}, {"[!a]*", "b", true}, {"[!a]*", "a", false},
		{"a?c", "abc", true}, {"a.c", "abc", false},
	} {
		re, err := globRegexp(c.pattern)
		if err != nil || re.MatchString(c.path) != c.want {
			t.Errorf("%s ~ %s: %v (err %v)", c.pattern, c.path, !c.want, err)
		}
	}
}

func TestWindowsNodePaths(t *testing.T) {
	tools := New(&target.Node{}, "C:/Users/owner/app")
	for input, want := range map[string]string{
		`src\main.go`:     "C:/Users/owner/app/src/main.go",
		`D:\dir\file.txt`: "D:/dir/file.txt",
		"../../../..":     "C:/",
	} {
		if got := tools.abs(input); got != want {
			t.Errorf("%q resolved to %q, want %q", input, got, want)
		}
	}
	if !strings.Contains(tools.schemas()[0].Description, "PowerShell") {
		t.Fatal("wrong shell for Windows")
	}
}

func TestMCPCancelOnlyMatchingCall(t *testing.T) {
	root := t.TempDir()
	r, w := io.Pipe()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- New(target.Local{}, root).Serve(t.Context(), r, &out) }()
	defer w.Close()
	io.WriteString(w, `{"id":"a","method":"tools/call","params":{"name":"Bash","arguments":{"command":"touch started; sleep 30 & wait"}}}
{"id":"b","method":"tools/call","params":{"name":"Bash","arguments":{"command":"echo alive"}}}
`)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	io.WriteString(w, `{"method":"notifications/cancelled","params":{"requestId":"a"}}
`)
	w.Close()
	select {
	case err := <-done:
		if err != nil || !strings.Contains(out.String(), "alive") || strings.Contains(out.String(), `"id":"a"`) {
			t.Fatalf("%v: %s", err, out.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not stop process tree")
	}
}

func TestReadOnlyTools(t *testing.T) {
	tl := New(target.Local{}, t.TempDir())
	tl.Restricted = true
	if len(tl.schemas()) != len(ReadOnly) {
		t.Fatal(tl.schemas())
	}
	for _, name := range []string{"Bash", "Edit", "Write", "KillShell"} {
		if got := call(t, tl, name, map[string]any{"command": "true"}); !got.IsError || !strings.Contains(textOf(got), "read-only") {
			t.Fatal(got)
		}
	}
}
