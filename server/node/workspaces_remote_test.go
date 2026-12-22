package node

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/hub/sshx"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/sshdtest"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/store"
	wstarget "github.com/kheesu/tether/server/node/target"
)

// A workspace on an ssh host keeps its target, is found again by host and
// path, and has no local path for the node's file services.
func TestRemoteWorkspace(t *testing.T) {
	cfg := sshdtest.Start(t, "", t.TempDir())
	targets := wstarget.NewRegistry(&sshx.Client{ConfigFile: cfg, ControlDir: t.TempDir()})
	defer targets.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	w, err := loadWorkspaces(st, func(*nodev1.Event) {}, filepath.Join(t.TempDir(), "scripts.json"), targets)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ws, err := w.create(sshdtest.Alias+":"+dir+"/", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if ws.Target != "ssh:"+sshdtest.Alias || ws.Path != dir || ws.Title != filepath.Base(dir) {
		t.Fatalf("workspace %v", ws)
	}
	again, err := w.create(dir, "", "ssh:"+sshdtest.Alias)
	if err != nil || again.Name != ws.Name {
		t.Fatalf("again %v %v", again, err)
	}
	// The same directory on this node is another workspace.
	if local, err := w.create(dir, "", ""); err != nil || local.Name == ws.Name || local.Target != "" {
		t.Fatalf("local %v %v", local, err)
	}
	if _, err := w.Path(ws.Name); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("path of a remote workspace: %v", err)
	}
	if target, d, err := w.Location(ws.Name); err != nil || target != ws.Target || d != dir {
		t.Fatalf("location %s %s %v", target, d, err)
	}
	if _, err := w.create(sshdtest.Alias+":"+dir+"/missing", "", ""); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("missing dir: %v", err)
	}
	reloaded, err := loadWorkspaces(st, func(*nodev1.Event) {}, "", targets)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reloaded.get(ws.Name); err != nil || got.Target != ws.Target {
		t.Fatalf("reloaded %v %v", got, err)
	}

	// The node checks that the host answers, and says when it stops.
	tw := &targetWatch{w: w, targets: targets}
	tw.check(t.Context())
	if got, _ := w.get(ws.Name); !got.GetTargetStatus().GetReachable() || got.TargetStatus.CheckTime == nil {
		t.Fatalf("status %v", got.GetTargetStatus())
	}
	conf, _ := os.ReadFile(cfg)
	down := regexp.MustCompile(`(?m)^(\s*Port )\d+`).ReplaceAllString(string(conf), "${1}1")
	os.WriteFile(cfg, []byte(down), 0o600)
	targets.SSH.CloseMaster(sshdtest.Alias)
	tw.check(t.Context())
	if got, _ := w.get(ws.Name); got.GetTargetStatus().GetReachable() || got.TargetStatus.Error == "" {
		t.Fatalf("status of a host that is down %v", got.GetTargetStatus())
	}
	os.WriteFile(cfg, conf, 0o600)

	// The repository's scripts are read on the host.
	if list, err := w.listScripts(t.Context(), ws.Name); err != nil || len(list) != 0 {
		t.Fatalf("no manifest: %v %v", list, err)
	}
	os.MkdirAll(filepath.Join(dir, ".tether"), 0o755)
	os.WriteFile(filepath.Join(dir, ".tether", "scripts.json"), []byte(`{"scripts":[{"id":"test","name":"Test","command":"make test"}]}`), 0o644)
	if sc, err := w.script(t.Context(), ws.Name, "repo:test"); err != nil || sc.Command != "make test" {
		t.Fatalf("repo script: %v %v", sc, err)
	}
}

// A session of a workspace on an ssh host starts its agent in a scratch
// directory of the node, with the tools for the host's directory.
func TestRemoteSessionSpec(t *testing.T) {
	cfg := sshdtest.Start(t, "", t.TempDir())
	log := newAgentLog()
	root := t.TempDir()
	n := openNode(t, root, log)
	defer n.Close()
	n.targets.SSH.ConfigFile = cfg
	dir := t.TempDir()
	ws, err := n.workspaces.create(sshdtest.Alias+":"+dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = n.sessions.Create(t.Context(), &nodev1.CreateSessionRequest{Workspace: ws.Name, Agent: "one", Text: "hi"})
	t.Logf("create: %v", err)
	log.mu.Lock()
	specs := slices.Clone(log.specs)
	log.mu.Unlock()
	if len(specs) != 1 {
		t.Fatalf("started %d times", len(specs))
	}
	spec := specs[0]
	r := spec.Remote
	if r == nil || r.Target != "ssh:"+sshdtest.Alias || r.Dir != dir {
		t.Fatalf("remote %+v", r)
	}
	if !strings.HasPrefix(spec.Cwd, filepath.Join(root, "runs")+string(filepath.Separator)) {
		t.Fatalf("cwd %s", spec.Cwd)
	}
	want := []string{"mcp-target", "--target", "ssh:" + sshdtest.Alias, "--root", dir}
	if len(r.Tools) < 6 || !slices.Equal(r.Tools[1:6], want) {
		t.Fatalf("tools %q", r.Tools)
	}

	// An agent's own interface runs on this node, in a scratch directory of
	// the workspace, working on the host.
	_, argv, scratch, err := n.sessions.InteractiveIn("one", ws.Name)
	if err != nil || argv[len(argv)-1] != dir || !strings.HasPrefix(scratch, filepath.Join(root, "runs", "workspaces")+string(filepath.Separator)) {
		t.Fatalf("interactive %q in %q: %v", argv, scratch, err)
	}
	if _, err := os.Stat(scratch); err != nil {
		t.Fatal(err)
	}

	// An agent without remote tools runs in the scratch directory too, with
	// AGENTS.md telling it to work over ssh, and network access to do so.
	_, argv, scratch, err = n.sessions.InteractiveIn("two", ws.Name)
	if err != nil || len(argv) != 1 {
		t.Fatalf("interactive without remote tools %q: %v", argv, err)
	}
	if b, err := os.ReadFile(filepath.Join(scratch, "AGENTS.md")); err != nil || !strings.Contains(string(b), dir) {
		t.Fatalf("terminal AGENTS.md: %s %v", b, err)
	}
	_, err = n.sessions.Create(t.Context(), &nodev1.CreateSessionRequest{Workspace: ws.Name, Agent: "two", Text: "hi"})
	t.Logf("create without remote tools: %v", err)
	log.mu.Lock()
	specs = slices.Clone(log.specs)
	log.mu.Unlock()
	if len(specs) != 2 {
		t.Fatalf("started %d times", len(specs))
	}
	if spec := specs[1]; spec.Remote != nil || !spec.Network || !strings.HasPrefix(spec.Cwd, filepath.Join(root, "runs")+string(filepath.Separator)) {
		t.Fatalf("spec without remote tools: remote %+v network %v cwd %s", spec.Remote, spec.Network, spec.Cwd)
	} else if b, err := os.ReadFile(filepath.Join(spec.Cwd, "AGENTS.md")); err != nil || !strings.Contains(string(b), sshdtest.Alias) {
		t.Fatalf("session AGENTS.md: %s %v", b, err)
	}
	local, err := n.workspaces.create(t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, scratch, err := n.sessions.InteractiveIn("two", local.Name); err != nil || scratch != "" {
		t.Fatalf("local workspace: %q %v", scratch, err)
	}
}

// A session of a remote workspace may get its own worktree, made and
// removed on the host; its agent's tools work there.
func TestRemoteWorktree(t *testing.T) {
	cfg := sshdtest.Start(t, "", t.TempDir())
	log := newAgentLog()
	n := openNode(t, t.TempDir(), log)
	defer n.Close()
	n.targets.SSH.ConfigFile = cfg
	n.targets.SSH.ControlDir = t.TempDir()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
		cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	ws, err := n.workspaces.create(sshdtest.Alias+":"+dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := n.sessions.Create(t.Context(), &nodev1.CreateSessionRequest{Workspace: ws.Name, Agent: "one", Text: "hi", WorktreeBranch: "try/it"})
	if err != nil {
		t.Fatal(err)
	}
	wt := sess.WorktreePath
	if !strings.HasPrefix(wt, dir+".worktrees/") || sess.WorktreeBranch != "try/it" {
		t.Fatalf("worktree %q on %q", wt, sess.WorktreeBranch)
	}
	if _, err := os.Stat(filepath.Join(wt, ".git")); err != nil {
		t.Fatalf("no checkout: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		log.mu.Lock()
		started := len(log.specs)
		var r *driver.Remote
		if started > 0 {
			r = log.specs[0].Remote
		}
		log.mu.Unlock()
		if started > 0 {
			if r == nil || r.Dir != wt || !slices.Contains(r.Tools, wt) {
				t.Fatalf("remote %+v", r)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent didn't start")
		}
	}

	list, err := gitService{n}.ListWorktrees(t.Context(), &nodev1.ListWorktreesRequest{Workspace: ws.Name})
	if err != nil || len(list.Worktrees) != 2 || list.Worktrees[1].Path != wt {
		t.Fatalf("worktrees %v %v", list, err)
	}
	if err := n.sessions.Delete(t.Context(), sess.Name, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("worktree kept: %v", err)
	}
}

// The directory browser and new folders reach an ssh host given as host:path.
// The sshd runs as the current user, so ~ there is the real home directory:
// the test only lists it and writes elsewhere.
func TestBrowseRemote(t *testing.T) {
	cfg := sshdtest.Start(t, "", t.TempDir())
	n := openNode(t, t.TempDir(), newAgentLog())
	defer n.Close()
	n.targets.SSH.ConfigFile = cfg
	svc := workspaceService{n}
	host := sshdtest.Alias
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if res, err := svc.BrowseDirectory(t.Context(), &nodev1.BrowseDirectoryRequest{Path: host + ":~"}); err != nil || res.Path != host+":"+me.HomeDir {
		t.Fatalf("home listing %v %v", res, err)
	}
	base := t.TempDir()
	if _, err := svc.CreateDirectory(t.Context(), &nodev1.CreateDirectoryRequest{Parent: host + ":" + base, Name: "proj"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateDirectory(t.Context(), &nodev1.CreateDirectoryRequest{Parent: host + ":" + base, Name: "proj"}); connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Fatalf("again: %v", err)
	}
	if err := os.Mkdir(filepath.Join(base, "proj", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(base, "notes.txt"), nil, 0o644)
	res, err := svc.BrowseDirectory(t.Context(), &nodev1.BrowseDirectoryRequest{Path: host + ":" + base})
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != host+":"+base || res.Parent != host+":"+filepath.Dir(base) || len(res.Entries) != 2 {
		t.Fatalf("listing %v", res)
	}
	proj := res.Entries[0]
	if proj.Name != "proj" || !proj.Directory || !proj.GitRepository || proj.Path != host+":"+base+"/proj" {
		t.Fatalf("entry %v", proj)
	}
	ws, err := n.workspaces.create(proj.Path, "", "")
	if err != nil || ws.Target != "ssh:"+host || ws.Path != base+"/proj" {
		t.Fatalf("workspace %v %v", ws, err)
	}
}

// A terminal of a workspace on an ssh host is a login shell there, in the
// workspace's directory.
func TestRemoteTerminal(t *testing.T) {
	cfg := sshdtest.Start(t, "", t.TempDir())
	n := openNode(t, t.TempDir(), newAgentLog())
	defer n.Close()
	n.targets.SSH.ConfigFile = cfg
	n.targets.SSH.ControlDir = t.TempDir()
	dir := t.TempDir()
	ws, err := n.workspaces.create(sshdtest.Alias+":"+dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	svc := terminalService{n}
	if _, err := svc.CreateTerminal(t.Context(), &nodev1.CreateTerminalRequest{Workspace: ws.Name, Shell: "sh"}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("a shell chosen: %v", err)
	}
	res, err := svc.CreateTerminal(t.Context(), &nodev1.CreateTerminalRequest{Workspace: ws.Name, Command: "echo tether-$((6*7)) \"$PWD\""})
	if err != nil {
		t.Fatal(err)
	}
	if res.Terminal.Title != sshdtest.Alias {
		t.Errorf("title %q", res.Terminal.Title)
	}
	term, err := n.terminals.Get(res.Terminal.Name)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, out, detach := term.Attach()
	defer detach()
	seen := string(snapshot)
	waitFor := func(want string) {
		t.Helper()
		deadline := time.After(20 * time.Second)
		for !strings.Contains(seen, want) {
			select {
			case chunk, ok := <-out:
				if !ok {
					t.Fatalf("terminal ended: %q", seen)
				}
				seen += string(chunk)
			case <-deadline:
				t.Fatalf("no %q in %q", want, seen)
			}
		}
	}
	waitFor("tether-42 " + dir)

	// With tmux on the host, the shell outlives a dropped connection and the
	// terminal connects again; killing the terminal ends it.
	if _, err := exec.LookPath("tmux"); err != nil {
		svc.KillTerminal(t.Context(), &nodev1.KillTerminalRequest{Name: res.Terminal.Name})
		t.Skip("no tmux on the host")
	}
	session := remoteShellSession(strings.TrimPrefix(res.Terminal.Name, "terminals/"))
	term.Write([]byte("KEPT=tether-kept\r"))
	time.Sleep(500 * time.Millisecond)
	n.targets.SSH.CloseMaster(sshdtest.Alias)
	waitFor(l10n.T("Connection lost; connecting again"))
	seen = ""
	term.Write([]byte("echo \"$KEPT-$((1+1))\"\r"))
	waitFor("tether-kept-2")
	if _, err := svc.KillTerminal(t.Context(), &nodev1.KillTerminalRequest{Name: res.Terminal.Name}); err != nil {
		t.Fatal(err)
	}
	for i := 0; exec.Command("tmux", "has-session", "-t", "="+session).Run() == nil; i++ {
		if i == 100 {
			t.Fatalf("tmux session %s outlived its terminal", session)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// The files, search, git and review services serve a workspace on an ssh
// host from there.
func TestRemoteWorkspaceServices(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = T\n\temail = t@example.com\n"), 0o644)
	cfg := sshdtest.Start(t, "", home)
	n := openNode(t, t.TempDir(), newAgentLog())
	defer n.Close()
	n.targets.SSH.ConfigFile = cfg
	n.targets.SSH.ControlDir = t.TempDir()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("out/\n"), 0o644)
	git("add", ".")
	git("commit", "-q", "-m", "first")
	ws, err := n.workspaces.create(sshdtest.Alias+":"+dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	rev := reviewService{n}
	if r, err := rev.GetReview(ctx, &nodev1.GetReviewRequest{Workspace: ws.Name}); err != nil || len(r.Review.Files) != 0 {
		t.Fatalf("first review %v %v", r, err)
	}
	// The agent changes a file and makes one on the host.
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\nTWO\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("needle\n"), 0o644)
	os.Mkdir(filepath.Join(dir, "out"), 0o755)

	files := fileService{n}
	list, err := files.ListDirectory(ctx, &nodev1.ListDirectoryRequest{Workspace: ws.Name})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list.Entries {
		if e.Ignored {
			names = append(names, e.Path+"(ignored)")
		} else {
			names = append(names, e.Path)
		}
	}
	if want := []string{".git(ignored)", "out(ignored)", ".gitignore", "a.txt", "b.txt"}; !slices.Equal(names, want) {
		t.Fatalf("listing %q", names)
	}
	read, err := files.ReadFile(ctx, &nodev1.ReadFileRequest{Workspace: ws.Name, Path: "a.txt"})
	if err != nil || read.Text != "one\nTWO\n" {
		t.Fatalf("read %v %v", read, err)
	}
	if _, err := files.ReadFile(ctx, &nodev1.ReadFileRequest{Workspace: ws.Name, Path: "../x"}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("read outside: %v", err)
	}
	if _, err := files.WriteFile(ctx, &nodev1.WriteFileRequest{Workspace: ws.Name, Path: "c/d.txt", Text: "new\n"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "c", "d.txt")); string(b) != "new\n" {
		t.Fatalf("written %q", b)
	}
	found, err := files.SearchFiles(ctx, &nodev1.SearchFilesRequest{Workspace: ws.Name, Query: "d.txt"})
	if err != nil || len(found.Matches) == 0 || found.Matches[0].Path != "c/d.txt" {
		t.Fatalf("search files %v %v", found, err)
	}
	for _, req := range []*nodev1.SearchContentRequest{
		{Workspace: ws.Name, Query: "NEEDLE"},
		{Workspace: ws.Name, Query: "ne+dle", Regex: true},
	} {
		res, err := files.SearchContent(ctx, req)
		if err != nil || len(res.Files) != 1 || res.Files[0].Path != "b.txt" {
			t.Fatalf("search %q: %v %v", req.Query, res, err)
		}
	}
	if res, err := files.SearchContent(ctx, &nodev1.SearchContentRequest{Workspace: ws.Name, Query: "NEEDLE", CaseSensitive: true}); err != nil || len(res.Files) != 0 {
		t.Fatalf("case-sensitive search %v %v", res, err)
	}

	// The person saw c/d.txt written, so only the agent's changes await review.
	r, err := rev.GetReview(ctx, &nodev1.GetReviewRequest{Workspace: ws.Name})
	if err != nil {
		t.Fatal(err)
	}
	var pending []string
	for _, f := range r.Review.Files {
		pending = append(pending, f.Path)
	}
	if !slices.Equal(pending, []string{"a.txt", "b.txt"}) {
		t.Fatalf("pending %q", pending)
	}
	if _, err := rev.RejectFiles(ctx, &nodev1.RejectFilesRequest{Workspace: ws.Name, Paths: []string{"a.txt", "b.txt"}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "one\ntwo\n" {
		t.Fatalf("rejected a.txt %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("rejected b.txt: %v", err)
	}

	g := gitService{n}
	st, err := g.GetGitStatus(ctx, &nodev1.GetGitStatusRequest{Workspace: ws.Name})
	if err != nil || st.Status.Root != dir || len(st.Status.Files) != 1 || st.Status.Files[0].Path != "c/d.txt" || st.Status.Files[0].Insertions != 1 {
		t.Fatalf("status %v %v", st, err)
	}
	diff, err := g.GetGitDiff(ctx, &nodev1.GetGitDiffRequest{Workspace: ws.Name})
	if err != nil || !strings.Contains(diff.UnifiedDiff, "+new") {
		t.Fatalf("diff %v %v", diff, err)
	}
	if _, err := g.StageFiles(ctx, &nodev1.StageFilesRequest{Workspace: ws.Name, All: true}); err != nil {
		t.Fatal(err)
	}
	c, err := g.CommitChanges(ctx, &nodev1.CommitChangesRequest{Workspace: ws.Name, Message: "second"})
	if err != nil || c.Commit.Subject != "second" || len(c.Status.Files) != 0 {
		t.Fatalf("commit %v %v", c, err)
	}
	if r, err := rev.GetReview(ctx, &nodev1.GetReviewRequest{Workspace: ws.Name}); err != nil || len(r.Review.Files) != 0 {
		t.Fatalf("review after commit %v %v", r, err)
	}
}

// Even a persisted workspace whose destination has disappeared must never
// start an SSH fallback or silently use a matching directory on the runner.
func TestNodeTargetFailsClosed(t *testing.T) {
	log := newAgentLog()
	n := openNode(t, t.TempDir(), log)
	defer n.Close()
	dir := t.TempDir()
	if _, err := n.workspaces.create(dir, "", "node:offline"); err == nil {
		t.Fatal("created workspace without a relay")
	}
	if len(n.workspaces.list()) != 0 {
		t.Fatal("local workspace was created")
	}
	ws, err := n.workspaces.create(dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	n.workspaces.mu.Lock()
	id := strings.TrimPrefix(ws.Name, "workspaces/")
	n.workspaces.byID[id] = &nodev1.Workspace{Name: ws.Name, Path: dir, Target: "node:offline", CreateTime: ws.CreateTime}
	n.workspaces.mu.Unlock()
	_, err = n.sessions.Create(t.Context(), &nodev1.CreateSessionRequest{Agent: "two", Workspace: ws.Name, Text: "hello"})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("unsupported session: %v", err)
	}
	if _, _, _, err = n.sessions.InteractiveIn("two", ws.Name); !errors.Is(err, driver.ErrRemoteUnsupported) {
		t.Fatalf("interactive fallback: %v", err)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.specs) != 0 {
		t.Fatal("agent was started")
	}
}
