package node

import (
	"cmp"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/files"
	"github.com/kheesu/tether/server/node/git"
	wstarget "github.com/kheesu/tether/server/node/target"

	"github.com/kheesu/tether/server/internal/l10n"
)

// The Connect handlers of FileService and the raw bytes beside it. They only
// translate requests; the behavior lives in files.

// fileIndex caches the searchable paths of every workspace.
var fileIndex files.Index

type fileService struct{ n *Node }

func (s fileService) ListDirectory(ctx context.Context, req *nodev1.ListDirectoryRequest) (*nodev1.ListDirectoryResponse, error) {
	ctx, dir, err := s.n.workspaces.At(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	return files.List(ctx, dir, req.Path)
}

func (s fileService) ReadFile(ctx context.Context, req *nodev1.ReadFileRequest) (*nodev1.ReadFileResponse, error) {
	ctx, dir, err := s.n.workspaces.At(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	return files.Read(ctx, dir, req.Path)
}

func (s fileService) WriteFile(ctx context.Context, req *nodev1.WriteFileRequest) (*nodev1.WriteFileResponse, error) {
	ctx, dir, err := s.n.workspaces.At(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := s.n.review.WriteFile(ctx, req.Workspace, dir, req.Path, req.Text, req.ExpectedSha256, req.Force)
	if err != nil {
		return nil, err
	}
	fileIndex.Invalidate(ctx, dir)
	return res, nil
}

// ReadExternalFile reads a file outside the workspaces from where agents
// write: their own directories, the workspaces, the sessions' worktrees, or
// another linked worktree sharing a workspace repository's git common dir.
func (s fileService) ReadExternalFile(ctx context.Context, req *nodev1.ReadExternalFileRequest) (*nodev1.ReadExternalFileResponse, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err.Error()).WithCause(err)
	}
	roots := files.AgentDirs(home)
	wss := s.n.workspaces.list()
	for _, ws := range wss {
		if ws.Target == "" { // the others' files are on other machines
			roots = append(roots, ws.Path)
		}
	}
	for _, sess := range s.n.sessions.List() {
		if sess.WorktreePath != "" {
			roots = append(roots, sess.WorktreePath)
		}
	}
	res, err := files.ReadExternal(home, req.Path, roots)
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		return res, err
	}
	if wtRoot := linkedWorktreeRoot(ctx, home, req.Path, wss); wtRoot != "" {
		return files.ReadExternal(home, req.Path, []string{wtRoot})
	}
	return nil, err
}

// WriteExternalFile writes a text file in the agents' own directories.
func (s fileService) WriteExternalFile(ctx context.Context, req *nodev1.WriteExternalFileRequest) (*nodev1.WriteExternalFileResponse, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err.Error()).WithCause(err)
	}
	return files.WriteExternal(home, req.Path, req.Text, req.ExpectedSha256, files.WritableAgentDirs(home))
}

func linkedWorktreeRoot(ctx context.Context, home, path string, wss []*nodev1.Workspace) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[1:])
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(filepath.FromSlash(path)))
	if err != nil {
		return ""
	}
	dir := filepath.Dir(real)
	common, err := git.CommonDir(ctx, dir)
	if err != nil || common == "" {
		return ""
	}
	for _, ws := range wss {
		if ws.Target != "" {
			continue
		}
		if wsCommon, err := git.CommonDir(ctx, ws.Path); err == nil && wsCommon == common {
			root, err := git.Root(ctx, dir)
			if err != nil {
				return ""
			}
			return root
		}
	}
	return ""
}

func (s fileService) SearchFiles(ctx context.Context, req *nodev1.SearchFilesRequest) (*nodev1.SearchFilesResponse, error) {
	ctx, dir, err := s.n.workspaces.At(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	n, err := limit(req.Limit, 50)
	if err != nil {
		return nil, err
	}
	matches, err := fileIndex.Search(ctx, dir, req.Query, n)
	if err != nil {
		return nil, err
	}
	return &nodev1.SearchFilesResponse{Matches: matches}, nil
}

func (s fileService) SearchContent(ctx context.Context, req *nodev1.SearchContentRequest) (*nodev1.SearchContentResponse, error) {
	ctx, dir, err := s.n.workspaces.At(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	maxMatches, err := limit(req.MaxMatches, 500)
	if err != nil {
		return nil, err
	}
	return fileIndex.SearchContent(ctx, dir, files.GrepOptions{
		Query:         req.Query,
		Regex:         req.Regex,
		CaseSensitive: req.CaseSensitive,
		WholeWord:     req.WholeWord,
		IncludeGlob:   req.IncludeGlob,
		ExcludeGlob:   req.ExcludeGlob,
		MaxMatches:    maxMatches,
	})
}

// limit is a request's limit on how many it lists, def when 0.
func limit(n int32, def int) (int, error) {
	if n < 0 {
		return 0, connect.Errorf(connect.CodeInvalidArgument, l10n.T("limit can't be negative: %d"), n)
	}
	return cmp.Or(int(n), def), nil
}

// rawHandler serves the bytes of a workspace's file at
// GET /raw?workspace={workspace}&path={path}[&download=1].
type rawHandler struct{ n *Node }

func (h rawHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	files.Raw(h.n.workspaces).ServeHTTP(w, r)
}

// uploadRawHandler writes a file into a workspace directory at
// POST /raw?workspace={workspace}&dir={dir}&name={name}.
type uploadRawHandler struct{ n *Node }

func (h uploadRawHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	files.Upload(h.n.workspaces, fileIndex.Invalidate).ServeHTTP(w, r)
}

// mediaHandler serves media files (images, video, audio, PDF) at an absolute
// path on the node: GET /media?path={absPath}[&download=1].
type mediaHandler struct{}

func (mediaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	files.Media().ServeHTTP(w, r)
}

// resolveTransferRoot maps a workspace (and optional session, to honor its
// git worktree) to the target and directory used for file/directory transfers.
func (n *Node) resolveTransferRoot(workspace, sessionName string) (wstarget.Target, string, error) {
	if sessionName != "" {
		sess, err := n.sessions.Get(sessionName)
		if err != nil {
			return nil, "", err
		}
		snap, err := sess.Snapshot(context.Background())
		if err != nil {
			return nil, "", err
		}
		if workspace == "" {
			workspace = snap.Workspace
		}
		if snap.WorktreePath != "" {
			return wstarget.Local{}, snap.WorktreePath, nil
		}
	}
	return n.workspaces.Place(workspace)
}

type exportTransferHandler struct{ n *Node }

func (h exportTransferHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	files.ExportTransferHandler(h.n.resolveTransferRoot).ServeHTTP(w, r)
}

type importTransferHandler struct{ n *Node }

func (h importTransferHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	files.ImportTransferHandler(h.n.resolveTransferRoot, fileIndex.Invalidate).ServeHTTP(w, r)
}
