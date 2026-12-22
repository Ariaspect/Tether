package node

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/node/store"
	wstarget "github.com/kheesu/tether/server/node/target"

	"github.com/kheesu/tether/server/internal/l10n"
)

// workspaces are the directories sessions run in.
type workspaces struct {
	store       *store.Store
	publish     func(*nodev1.Event)
	nodeScripts string
	targets     *wstarget.Registry

	mu   sync.Mutex
	byID map[string]*nodev1.Workspace
}

func loadWorkspaces(st *store.Store, publish func(*nodev1.Event), nodeScripts string, targets *wstarget.Registry) (*workspaces, error) {
	list, err := st.Workspaces()
	if err != nil {
		return nil, err
	}
	w := &workspaces{
		store:       st,
		publish:     publish,
		nodeScripts: nodeScripts,
		targets:     targets,
		byID:        make(map[string]*nodev1.Workspace, len(list)),
	}
	for _, ws := range list {
		id, _ := ids.ID("workspaces", ws.Name)
		// Written before paths were given with forward slashes on Windows.
		if ws.Target == "" {
			ws.Path = filepath.ToSlash(ws.Path)
		}
		// The status is the running node's view; targetWatch gives it anew.
		ws.TargetStatus = nil
		w.byID[id] = ws
	}
	return w, nil
}

func (w *workspaces) get(name string) (*nodev1.Workspace, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ws, err := w.lookup(name)
	return ws, err
}

// lookup returns the workspace's id and the workspace. w.mu is held.
func (w *workspaces) lookup(name string) (string, *nodev1.Workspace, error) {
	id, ok := ids.ID("workspaces", name)
	if !ok {
		return "", nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not a workspace name", name)
	}
	ws, ok := w.byID[id]
	if !ok {
		return "", nil, connect.Errorf(connect.CodeNotFound, "%s not found", name)
	}
	return id, ws, nil
}

// Path is the workspace's directory on this node. A workspace on another
// target has none: what reads local paths (knowledge, worktrees, ports)
// would reach the wrong machine. Place and At reach the target.
func (w *workspaces) Path(name string) (string, error) {
	ws, err := w.get(name)
	if err != nil {
		return "", err
	}
	if ws.Target != "" {
		return "", connect.Errorf(connect.CodeFailedPrecondition, "%s is on %s; this isn't available there yet", cmp.Or(ws.Title, name), ws.Target)
	}
	return ws.Path, nil
}

// EnsureLocalWorkspace registers the working directory of a native session.
func (w *workspaces) EnsureLocalWorkspace(dir string) (string, error) {
	ws, err := w.create(dir, "", "local")
	if err != nil {
		return "", err
	}
	return ws.Name, nil
}

// Location is where the workspace is: its target ("" for this node) and its
// directory there.
func (w *workspaces) Location(name string) (targetID, dir string, err error) {
	ws, err := w.get(name)
	if err != nil {
		return "", "", err
	}
	return ws.Target, ws.Path, nil
}

func (w *workspaces) list() []*nodev1.Workspace {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]*nodev1.Workspace, 0, len(w.byID))
	for _, ws := range w.byID {
		out = append(out, ws)
	}
	slices.SortFunc(out, func(a, b *nodev1.Workspace) int {
		return cmp.Compare(a.CreateTime.AsTime().UnixNano(), b.CreateTime.AsTime().UnixNano())
	})
	return out
}

func (w *workspaces) create(path, title, targetID string) (*nodev1.Workspace, error) {
	if targetID == "" {
		if host, rest, ok := wstarget.SplitRemote(path); ok && !filepath.IsAbs(path) {
			targetID, path = "ssh:"+host, rest
		}
	}
	if targetID != "" && targetID != "local" {
		return w.createRemote(path, title, targetID)
	}
	if !filepath.IsAbs(path) {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not an absolute path", path)
	}
	// The real path, as the agents working in it and git tell theirs.
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%v", err)
	}
	// Given with forward slashes, as every path the node gives: C:/Users/me/app.
	path = filepath.ToSlash(resolved)
	info, err := os.Stat(path)
	if err != nil {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%v", err)
	}
	if !info.IsDir() {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%s is not a directory", path)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ws := range w.byID {
		if ws.Target == "" && ws.Path == path {
			return ws, nil
		}
	}
	id := ids.New()
	ws := &nodev1.Workspace{
		Name:       ids.Name("workspaces", id),
		Path:       path,
		Title:      cmp.Or(title, filepath.Base(path)),
		CreateTime: timestamppb.Now(),
	}
	if err := w.store.PutWorkspace(id, ws); err != nil {
		return nil, err
	}
	w.byID[id] = ws
	w.publish(&nodev1.Event{Kind: &nodev1.Event_Workspace{Workspace: &nodev1.WorkspaceChanged{Workspace: ws}}})
	return ws, nil
}

// createRemote adds a workspace whose files are on another target.
func (w *workspaces) createRemote(dir, title, targetID string) (*nodev1.Workspace, error) {
	t, err := w.targets.Get(targetID)
	if err != nil {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if n, ok := t.(*wstarget.Node); ok {
		dir, err = n.Resolve(ctx, dir)
		if err != nil {
			return nil, err
		}
	} else {
		if dir == "" || dir == "~" || strings.HasPrefix(dir, "~/") {
			home, err := t.FS().Home(ctx)
			if err != nil {
				return nil, connect.Errorf(connect.CodeUnavailable, "%s: %v", targetID, err)
			}
			dir = home + strings.TrimPrefix(dir, "~")
		}
		if !strings.HasPrefix(dir, "/") {
			return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not an absolute path", dir)
		}
		dir = pathpkg.Clean(dir)
		info, err := t.FS().Stat(ctx, dir)
		if err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, "%s on %s: %v", dir, targetID, err)
		}
		if !info.IsDir() {
			return nil, connect.Errorf(connect.CodeInvalidArgument, "%s on %s is not a directory", dir, targetID)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ws := range w.byID {
		if ws.Target == targetID && ws.Path == dir {
			return ws, nil
		}
	}
	id := ids.New()
	ws := &nodev1.Workspace{
		Name:       ids.Name("workspaces", id),
		Path:       dir,
		Title:      cmp.Or(title, pathpkg.Base(dir)),
		CreateTime: timestamppb.Now(),
		Target:     targetID,
	}
	if err := w.store.PutWorkspace(id, ws); err != nil {
		return nil, err
	}
	w.byID[id] = ws
	w.publish(&nodev1.Event{Kind: &nodev1.Event_Workspace{Workspace: &nodev1.WorkspaceChanged{Workspace: ws}}})
	return ws, nil
}

// update retitles the workspace and, when scripts is set, replaces its
// scripts, giving new ones an id.
func (w *workspaces) update(name string, title *string, scripts *nodev1.ProjectScripts) (*nodev1.Workspace, error) {
	for _, sc := range scripts.GetScripts() {
		if sc.Name == "" || sc.Command == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("The script's name and command can't be empty"))
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	id, prev, err := w.lookup(name)
	if err != nil {
		return nil, err
	}
	// Workspaces in the map may be read by a response being sent; replace, not change.
	ws := proto.Clone(prev).(*nodev1.Workspace)
	if title != nil {
		ws.Title = cmp.Or(*title, filepath.Base(ws.Path))
	}
	if scripts != nil {
		ws.Scripts = scripts.Scripts
		for _, sc := range ws.Scripts {
			sc.Id = cmp.Or(sc.Id, ids.New())
			sc.Source = nodev1.ScriptSource_SCRIPT_SOURCE_UNSPECIFIED
		}
	}
	if err := w.store.PutWorkspace(id, ws); err != nil {
		return nil, err
	}
	w.byID[id] = ws
	w.publish(&nodev1.Event{Kind: &nodev1.Event_Workspace{Workspace: &nodev1.WorkspaceChanged{Workspace: ws}}})
	return ws, nil
}

// listScripts merges scripts from the app, the workspace's .tether/scripts.json,
// and the node's scripts.json in that order.
func (w *workspaces) listScripts(ctx context.Context, name string) ([]*nodev1.ProjectScript, error) {
	ws, err := w.get(name)
	if err != nil {
		return nil, err
	}
	repo, err := w.repoScripts(ctx, name)
	if err != nil {
		return nil, err
	}
	nodeList, err := loadScriptManifest(ctx, wstarget.Local{}.FS(), w.nodeScripts, "node:", nodev1.ScriptSource_SCRIPT_SOURCE_NODE)
	if err != nil {
		return nil, err
	}
	out := make([]*nodev1.ProjectScript, 0, len(ws.Scripts)+len(repo)+len(nodeList))
	out = append(out, ws.Scripts...)
	out = append(out, repo...)
	out = append(out, nodeList...)
	return out, nil
}

// repoScripts reads the workspace's .tether/scripts.json on its target.
func (w *workspaces) repoScripts(ctx context.Context, name string) ([]*nodev1.ProjectScript, error) {
	t, dir, err := w.Place(name)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(dir, ".tether", "scripts.json")
	if _, local := t.(wstarget.Local); !local {
		file = pathpkg.Join(dir, ".tether", "scripts.json")
	}
	return loadScriptManifest(ctx, t.FS(), file, "repo:", nodev1.ScriptSource_SCRIPT_SOURCE_REPOSITORY)
}

// script returns the workspace's script with id from whichever source owns it.
func (w *workspaces) script(ctx context.Context, name, id string) (*nodev1.ProjectScript, error) {
	ws, err := w.get(name)
	if err != nil {
		return nil, err
	}
	var list []*nodev1.ProjectScript
	switch {
	case strings.HasPrefix(id, "repo:"):
		list, err = w.repoScripts(ctx, name)
	case strings.HasPrefix(id, "node:"):
		list, err = loadScriptManifest(ctx, wstarget.Local{}.FS(), w.nodeScripts, "node:", nodev1.ScriptSource_SCRIPT_SOURCE_NODE)
	default:
		list = ws.Scripts
	}
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(sc *nodev1.ProjectScript) bool { return sc.Id == id })
	if i < 0 {
		return nil, connect.Errorf(connect.CodeNotFound, "%s has no script %q", name, id)
	}
	return list[i], nil
}

func (w *workspaces) delete(name string) error {
	if _, err := w.get(name); err != nil {
		return err
	}
	id, _ := ids.ID("workspaces", name)
	if err := w.store.DeleteWorkspace(id); err != nil {
		return err
	}
	w.mu.Lock()
	delete(w.byID, id)
	w.mu.Unlock()
	w.publish(&nodev1.Event{Kind: &nodev1.Event_WorkspaceRemoved{WorkspaceRemoved: &nodev1.WorkspaceRemoved{Name: name}}})
	return nil
}

// browse lists a directory, directories first: path is absolute, or "~" or
// "~/..." under the home directory, which an empty path lists too. Its paths
// have forward slashes; on Windows "/", above the drives' roots, lists the drives.
func browse(path string) (*nodev1.BrowseDirectoryResponse, error) {
	if res, ok, err := browseRoots(path); ok {
		return res, err
	}
	if path == "" {
		path = "~"
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(home, path[1:])
	}
	if !filepath.IsAbs(path) {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not an absolute path", path)
	}
	path = filepath.Clean(path)
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%v", err)
	}
	res := &nodev1.BrowseDirectoryResponse{Path: filepath.ToSlash(path), Parent: rootsPath}
	if parent := filepath.Dir(path); parent != path {
		res.Parent = filepath.ToSlash(parent)
	}
	for _, e := range entries {
		entry := &nodev1.DirectoryEntry{Name: e.Name(), Directory: e.IsDir(), Path: filepath.ToSlash(filepath.Join(path, e.Name()))}
		if e.IsDir() {
			_, err := os.Stat(filepath.Join(path, e.Name(), ".git"))
			entry.GitRepository = err == nil
		}
		res.Entries = append(res.Entries, entry)
	}
	slices.SortFunc(res.Entries, func(a, b *nodev1.DirectoryEntry) int {
		if a.Directory != b.Directory {
			if a.Directory {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return res, nil
}

// createDirectory makes the directory name, one path element, in the existing
// directory parent and gives its entry.
func createDirectory(parent, name string) (*nodev1.DirectoryEntry, error) {
	if !filepath.IsAbs(parent) {
		return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("%q isn't an absolute path"), parent)
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("%q can't be used as a folder name"), name)
	}
	if err := checkDirName(name); err != nil {
		return nil, err
	}
	dir := filepath.Join(parent, name)
	// The umask decides the mode, as it does for mkdir.
	if err := os.Mkdir(dir, 0o777); errors.Is(err, fs.ErrExist) {
		return nil, connect.Errorf(connect.CodeAlreadyExists, l10n.T("A file or folder named %q already exists"), name)
	} else if err != nil {
		code := connect.CodeInvalidArgument
		switch {
		case errors.Is(err, fs.ErrNotExist):
			code = connect.CodeNotFound
		case errors.Is(err, fs.ErrPermission):
			code = connect.CodePermissionDenied
		}
		return nil, connect.NewError(code, err.Error()).WithCause(err)
	}
	return &nodev1.DirectoryEntry{Name: name, Directory: true, Path: filepath.ToSlash(dir)}, nil
}
