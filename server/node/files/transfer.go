package files

import (
	"archive/tar"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"

	"connectrpc.com/connect/v2"

	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/target"
)

const (
	// MaxTransferFiles caps the number of files in one directory copy.
	MaxTransferFiles = 1000
	// MaxTransferFileBytes caps a single transferred file (matches maxUploadBytes).
	MaxTransferFileBytes = maxUploadBytes
	// MaxTransferBytes caps total bytes across all files in one transfer.
	MaxTransferBytes = 256 << 20

	maxListedTransferPaths = 200

	// HeaderTransferKind carries "file" or "dir" on export responses.
	HeaderTransferKind = "X-Tether-Transfer-Kind"
)

// TransferKind distinguishes a single-file transfer from a recursive directory transfer.
type TransferKind string

const (
	TransferKindFile TransferKind = "file"
	TransferKindDir  TransferKind = "dir"
)

type transferEntry struct {
	rel     string      // slash-separated path relative to the workspace root
	tarName string      // slash-separated path written to the tar stream
	size    int64
	mode    fs.FileMode
	isDir   bool
}

// TransferPlan describes the validated files to export from a source workspace.
type TransferPlan struct {
	Kind       TransferKind
	SourcePath string // slash-separated relative to root ("" for root)
	BaseName   string // base file or directory name ("" for root)
	FileCount  int
	TotalBytes int64
	entries    []transferEntry
}

// TransferResult summarizes a completed file or directory import.
type TransferResult struct {
	Kind           TransferKind `json:"kind"`
	DestPath       string       `json:"destPath"`
	FilesCopied    int          `json:"filesCopied"`
	BytesCopied    int64        `json:"bytesCopied"`
	Paths          []string     `json:"paths,omitempty"`
	TruncatedPaths bool         `json:"truncatedPaths,omitempty"`
}

// DefaultTransferDest returns the default destination path when the caller
// omits --dest: the source's base name, or "" (destination root) for the whole
// source workspace.
func DefaultTransferDest(srcPath string) string {
	clean := pathpkg.Clean(strings.ReplaceAll(strings.TrimSpace(srcPath), "\\", "/"))
	if clean == "." || clean == "/" || clean == "" {
		return ""
	}
	return pathpkg.Base(clean)
}

// PlanTransfer inspects path inside dir (using the target on ctx) and builds a
// bounded transfer plan for either a single file or a directory tree.
func PlanTransfer(ctx context.Context, dir, srcPath string) (*TransferPlan, error) {
	root, rel, err := openRoot(ctx, dir, srcPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	info, err := root.Stat(rel)
	if err != nil {
		return nil, fileError(err)
	}
	relSlash := slash(rel)
	base := ""
	if relSlash != "" {
		base = pathpkg.Base(relSlash)
	}

	if info.Mode().IsRegular() {
		if info.Size() > MaxTransferFileBytes {
			return nil, connect.Errorf(connect.CodeResourceExhausted, l10n.T("File %s exceeds the %d MiB transfer limit"), relSlash, MaxTransferFileBytes>>20)
		}
		return &TransferPlan{
			Kind:       TransferKindFile,
			SourcePath: relSlash,
			BaseName:   base,
			FileCount:  1,
			TotalBytes: info.Size(),
			entries: []transferEntry{{
				rel:     relSlash,
				tarName: base,
				size:    info.Size(),
				mode:    safeFileMode(info.Mode()),
			}},
		}, nil
	}

	if !info.IsDir() {
		return nil, connect.Errorf(connect.CodeFailedPrecondition, l10n.T("%s isn't a file or directory"), relSlash)
	}

	plan := &TransferPlan{
		Kind:       TransferKindDir,
		SourcePath: relSlash,
		BaseName:   base,
	}
	rootFS := root.FS()
	startDir := cmp.Or(relSlash, ".")
	if _, err := walkPlanDir(rootFS, startDir, "", plan); err != nil {
		return nil, err
	}
	return plan, nil
}

// walkPlanDir collects regular files and empty subdirectories under curDir,
// skipping .git and symlinks. It returns whether curDir contained any copied
// entry (file or subdirectory).
func walkPlanDir(fsys fs.FS, curDir, relPrefix string, plan *TransferPlan) (bool, error) {
	entries, err := fs.ReadDir(fsys, curDir)
	if err != nil {
		return false, fileError(err)
	}
	hasAny := false
	for _, d := range entries {
		name := d.Name()
		if name == ".git" {
			continue
		}
		if d.Type()&fs.ModeSymlink != 0 {
			continue
		}
		entryFSPath := name
		if curDir != "." {
			entryFSPath = pathpkg.Join(curDir, name)
		}
		tarPath := name
		if relPrefix != "" {
			tarPath = pathpkg.Join(relPrefix, name)
		}
		if d.IsDir() {
			hasAny = true
			childHasAny, err := walkPlanDir(fsys, entryFSPath, tarPath, plan)
			if err != nil {
				return false, err
			}
			if !childHasAny {
				plan.entries = append(plan.entries, transferEntry{
					rel:     entryFSPath,
					tarName: tarPath,
					isDir:   true,
				})
			}
			continue
		}
		if !d.Type().IsRegular() {
			continue
		}
		fi, err := d.Info()
		if err != nil {
			return false, fileError(err)
		}
		if fi.Size() > MaxTransferFileBytes {
			return false, connect.Errorf(connect.CodeResourceExhausted, l10n.T("File %s exceeds the %d MiB transfer limit"), entryFSPath, MaxTransferFileBytes>>20)
		}
		if plan.FileCount+1 > MaxTransferFiles {
			return false, connect.Errorf(connect.CodeResourceExhausted, l10n.T("Directory transfer exceeds the %d-file limit"), MaxTransferFiles)
		}
		if plan.TotalBytes+fi.Size() > MaxTransferBytes {
			return false, connect.Errorf(connect.CodeResourceExhausted, l10n.T("Directory transfer exceeds the %d MiB total size limit"), MaxTransferBytes>>20)
		}
		hasAny = true
		plan.FileCount++
		plan.TotalBytes += fi.Size()
		plan.entries = append(plan.entries, transferEntry{
			rel:     entryFSPath,
			tarName: tarPath,
			size:    fi.Size(),
			mode:    safeFileMode(fi.Mode()),
		})
	}
	return hasAny, nil
}

// WriteTar streams every entry in plan from dir (on ctx's target) as a tar
// archive to w.
func WriteTar(ctx context.Context, dir string, plan *TransferPlan, w io.Writer) error {
	root, err := target.FromContext(ctx).OpenRoot(dir)
	if err != nil {
		return fileError(err)
	}
	defer root.Close()

	tw := tar.NewWriter(w)
	for _, e := range plan.entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.isDir {
			if err := tw.WriteHeader(&tar.Header{
				Name:     e.tarName,
				Typeflag: tar.TypeDir,
				Mode:     0o755,
			}); err != nil {
				return err
			}
			continue
		}
		f, err := root.Open(filepath.FromSlash(e.rel))
		if err != nil {
			return fileError(err)
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			return fileError(err)
		}
		if fi.Size() > MaxTransferFileBytes {
			f.Close()
			return connect.Errorf(connect.CodeResourceExhausted, l10n.T("File %s exceeds the %d MiB transfer limit"), e.rel, MaxTransferFileBytes>>20)
		}
		err = tw.WriteHeader(&tar.Header{
			Name:     e.tarName,
			Typeflag: tar.TypeReg,
			Size:     fi.Size(),
			Mode:     int64(safeFileMode(fi.Mode())),
		})
		if err == nil {
			_, err = io.CopyN(tw, f, fi.Size())
		}
		f.Close()
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// ImportTar extracts a tar stream created by WriteTar into destPath inside dir
// (on ctx's target). When force is false, existing destination files are never
// overwritten.
func ImportTar(ctx context.Context, dir, destPath string, kind TransferKind, force bool, r io.Reader) (*TransferResult, error) {
	if kind != TransferKindFile && kind != TransferKindDir {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "invalid transfer kind %q", kind)
	}
	root, destRel, err := openRoot(ctx, dir, destPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	tr := tar.NewReader(r)

	if kind == TransferKindFile {
		hdr, err := tr.Next()
		if err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Empty or invalid file transfer stream: %v"), err)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Expected a regular file in transfer stream"))
		}
		baseName, err := validFilename(pathpkg.Base(strings.ReplaceAll(hdr.Name, "\\", "/")))
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
		}
		targetRel := destRel
		if targetRel == "." {
			targetRel = baseName
		} else if st, err := root.Stat(targetRel); err == nil && st.IsDir() {
			targetRel = filepath.Join(targetRel, baseName)
		}
		if st, err := root.Stat(targetRel); err == nil {
			if st.IsDir() {
				return nil, connect.Errorf(connect.CodeFailedPrecondition, l10n.T("%s is a directory"), slash(targetRel))
			}
			if !force {
				return nil, connect.Errorf(connect.CodeFailedPrecondition, l10n.T("%s already exists (pass --force to overwrite)"), slash(targetRel))
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, fileError(err)
		}

		n, err := writeAtomicStream(root, targetRel, tr, safeFileMode(fs.FileMode(hdr.Mode)), MaxTransferFileBytes)
		if err != nil {
			return nil, err
		}
		// Drain the tar EOF trailer so the writer's tw.Close() completes cleanly.
		_, _ = io.Copy(io.Discard, r)
		relOut := slash(targetRel)
		return &TransferResult{
			Kind:        TransferKindFile,
			DestPath:    relOut,
			FilesCopied: 1,
			BytesCopied: n,
			Paths:       []string{relOut},
		}, nil
	}

	// Directory import.
	if st, err := root.Stat(destRel); err == nil && !st.IsDir() {
		return nil, connect.Errorf(connect.CodeFailedPrecondition, l10n.T("%s already exists and isn't a directory"), slash(destRel))
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fileError(err)
	}
	if destRel != "." {
		if err := root.MkdirAll(destRel, 0o755); err != nil {
			return nil, fileError(err)
		}
	}

	res := &TransferResult{
		Kind:     TransferKindDir,
		DestPath: slash(destRel),
	}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid directory transfer stream: %v"), err)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		entryRel, err := cleanTransferEntry(hdr.Name)
		if err != nil {
			return nil, err
		}
		targetRel := entryRel
		if destRel != "." {
			targetRel = filepath.Join(destRel, entryRel)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(targetRel, 0o755); err != nil {
				return nil, fileError(err)
			}
		case tar.TypeReg:
			if res.FilesCopied+1 > MaxTransferFiles {
				return nil, connect.Errorf(connect.CodeResourceExhausted, l10n.T("Directory transfer exceeds the %d-file limit"), MaxTransferFiles)
			}
			if st, err := root.Stat(targetRel); err == nil {
				if st.IsDir() {
					return nil, connect.Errorf(connect.CodeFailedPrecondition, l10n.T("%s is a directory"), slash(targetRel))
				}
				if !force {
					return nil, connect.Errorf(connect.CodeFailedPrecondition, l10n.T("%s already exists (pass --force to overwrite)"), slash(targetRel))
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, fileError(err)
			}
			rem := MaxTransferBytes - res.BytesCopied
			limit := min(int64(MaxTransferFileBytes), rem)
			n, err := writeAtomicStream(root, targetRel, tr, safeFileMode(fs.FileMode(hdr.Mode)), limit)
			if err != nil {
				return nil, err
			}
			res.FilesCopied++
			res.BytesCopied += n
			if len(res.Paths) < maxListedTransferPaths {
				res.Paths = append(res.Paths, slash(targetRel))
			} else {
				res.TruncatedPaths = true
			}
		default:
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Unsupported entry type in transfer stream for %s"), hdr.Name)
		}
	}
	return res, nil
}

// CopyTree copies a file or directory directly from (srcCtx, srcDir, srcPath)
// to (dstCtx, dstDir, destPath) using the same tar stream logic as cross-node
// transfers.
func CopyTree(srcCtx context.Context, srcDir, srcPath string, dstCtx context.Context, dstDir, destPath string, force bool) (*TransferResult, error) {
	plan, err := PlanTransfer(srcCtx, srcDir, srcPath)
	if err != nil {
		return nil, err
	}
	return CopyPlan(srcCtx, srcDir, plan, dstCtx, dstDir, destPath, force)
}

// CopyPlan executes a previously inspected TransferPlan between two roots.
func CopyPlan(srcCtx context.Context, srcDir string, plan *TransferPlan, dstCtx context.Context, dstDir, destPath string, force bool) (*TransferResult, error) {
	pr, pw := io.Pipe()
	writeErrCh := make(chan error, 1)
	go func() {
		werr := WriteTar(srcCtx, srcDir, plan, pw)
		_ = pw.CloseWithError(werr)
		writeErrCh <- werr
	}()

	res, importErr := ImportTar(dstCtx, dstDir, destPath, plan.Kind, force, pr)
	_ = pr.CloseWithError(importErr)
	writeErr := <-writeErrCh
	if importErr != nil {
		return nil, importErr
	}
	if writeErr != nil {
		return nil, writeErr
	}
	return res, nil
}

// TransferRoot resolves a workspace/session request into its target and
// directory on a node.
type TransferRoot func(workspace, sessionName string) (target.Target, string, error)

// ExportTransferHandler serves GET /internal/transfer/export?workspace=...&session=...&path=...
func ExportTransferHandler(resolveRoot TransferRoot) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		t, dir, err := resolveRoot(q.Get("workspace"), q.Get("session"))
		if err != nil {
			writeTransferHTTPError(w, err)
			return
		}
		ctx := target.WithContext(r.Context(), t)
		plan, err := PlanTransfer(ctx, dir, q.Get("path"))
		if err != nil {
			writeTransferHTTPError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/x-tar")
		w.Header().Set(HeaderTransferKind, string(plan.Kind))
		w.WriteHeader(http.StatusOK)
		_ = WriteTar(ctx, dir, plan, w)
	})
}

// ImportTransferHandler serves POST /internal/transfer/import?workspace=...&session=...&dest=...&kind=...&force=...
func ImportTransferHandler(resolveRoot TransferRoot, onWrite func(ctx context.Context, wsDir string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		t, dir, err := resolveRoot(q.Get("workspace"), q.Get("session"))
		if err != nil {
			writeTransferHTTPError(w, err)
			return
		}
		ctx := target.WithContext(r.Context(), t)
		kind := TransferKind(q.Get("kind"))
		force := q.Get("force") == "1" || q.Get("force") == "true"
		res, err := ImportTar(ctx, dir, q.Get("dest"), kind, force, r.Body)
		if err != nil {
			writeTransferHTTPError(w, err)
			return
		}
		if onWrite != nil {
			onWrite(ctx, dir)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	})
}

func writeTransferHTTPError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := connect.CodeInternal
	msg := err.Error()
	if ce, ok := errors.AsType[*connect.Error](err); ok {
		code = ce.Code()
		msg = ce.Message()
		switch code {
		case connect.CodeInvalidArgument:
			status = http.StatusBadRequest
		case connect.CodeNotFound:
			status = http.StatusNotFound
		case connect.CodePermissionDenied:
			status = http.StatusForbidden
		case connect.CodeFailedPrecondition, connect.CodeAlreadyExists:
			status = http.StatusConflict
		case connect.CodeResourceExhausted:
			status = http.StatusRequestEntityTooLarge
		case connect.CodeCanceled:
			status = http.StatusRequestTimeout
		case connect.CodeUnavailable:
			status = http.StatusServiceUnavailable
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: code.String(), Message: msg})
}

func cleanTransferEntry(name string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(strings.ReplaceAll(name, "\\", "/")))
	if cleaned == "." || !filepath.IsLocal(cleaned) {
		return "", connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid path %q in transfer stream"), name)
	}
	first, _, _ := strings.Cut(filepath.ToSlash(cleaned), "/")
	if first == ".git" {
		return "", connect.Errorf(connect.CodeInvalidArgument, l10n.T("Refusing to write into .git (%q)"), name)
	}
	return cleaned, nil
}

func safeFileMode(m fs.FileMode) fs.FileMode {
	if m&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

func writeAtomicStream(root target.Root, targetRel string, r io.Reader, perm fs.FileMode, limit int64) (int64, error) {
	parent := filepath.Dir(targetRel)
	if parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return 0, fileError(err)
		}
	}
	tmp := filepath.Join(parent, ".tether-xfer-"+ids.New())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return 0, fileError(err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = f.Close()
			_ = root.Remove(tmp)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		return 0, fileError(err)
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if err != nil {
		return 0, fileError(err)
	}
	if n > limit {
		return 0, connect.NewError(connect.CodeResourceExhausted, l10n.T("Transfer exceeded size limit"))
	}
	if err := f.Close(); err != nil {
		return 0, fileError(err)
	}
	if err := root.Rename(tmp, targetRel); err != nil {
		return 0, fileError(err)
	}
	keep = true
	return n, nil
}
