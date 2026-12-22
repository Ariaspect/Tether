package target

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pkg/sftp"
)

// Root is a directory of a target. Names given to it are relative to it and
// may not leave it: an os.Root on this machine, which also stops symlinks
// that lead out; on an ssh host only the names are checked, and a symlink
// there leads wherever it points, as it would for the agent's own tools.
// Names may have the local separator or slashes.
type Root interface {
	Name() string
	Stat(name string) (fs.FileInfo, error)
	Lstat(name string) (fs.FileInfo, error)
	Open(name string) (File, error)
	// OpenFile opens a file to write.
	OpenFile(name string, flag int, perm fs.FileMode) (WFile, error)
	ReadFile(name string) ([]byte, error)
	MkdirAll(name string, perm fs.FileMode) error
	Remove(name string) error
	Rename(oldname, newname string) error
	// FS is the directory as an fs.FS, for fs.WalkDir and fs.ReadDir.
	FS() fs.FS
	Close() error
}

// WFile is a file opened to write.
type WFile interface {
	io.Writer
	io.Closer
	Chmod(fs.FileMode) error
}

type localRoot struct{ *os.Root }

func (Local) OpenRoot(dir string) (Root, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return localRoot{r}, nil
}

func (r localRoot) Open(name string) (File, error) {
	f, err := r.Root.Open(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (r localRoot) OpenFile(name string, flag int, perm fs.FileMode) (WFile, error) {
	f, err := r.Root.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// OpenRoot opens dir, which must be a directory.
func (t *SSH) OpenRoot(dir string) (Root, error) {
	info, err := t.FS().Stat(context.Background(), dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &fs.PathError{Op: "openroot", Path: dir, Err: errNotDir}
	}
	return sshRoot{t: t, dir: path.Clean(dir)}, nil
}

var errEscapes = errors.New("path escapes from parent")

// sshRoot is a directory of an ssh host.
type sshRoot struct {
	t   *SSH
	dir string
}

func (r sshRoot) Name() string { return r.dir }
func (r sshRoot) Close() error { return nil }
func (r sshRoot) FS() fs.FS    { return sshDirFS{r} }

// path is name in the directory, or an error when name would leave it.
func (r sshRoot) path(op, name string) (string, error) {
	if DrivePath(r.dir) {
		name = strings.ReplaceAll(name, "\\", "/")
		if strings.Contains(name, ":") {
			return "", errEscapes
		}
	}
	n := path.Clean(filepath.ToSlash(name))
	if !fs.ValidPath(n) {
		return "", &fs.PathError{Op: op, Path: name, Err: errEscapes}
	}
	return path.Join(r.dir, n), nil
}

func (r sshRoot) Stat(name string) (fs.FileInfo, error) {
	p, err := r.path("stat", name)
	if err != nil {
		return nil, err
	}
	return r.t.FS().Stat(context.Background(), p)
}

func (r sshRoot) Lstat(name string) (fs.FileInfo, error) {
	p, err := r.path("lstat", name)
	if err != nil {
		return nil, err
	}
	return r.t.FS().Lstat(context.Background(), p)
}

func (r sshRoot) Open(name string) (File, error) {
	p, err := r.path("open", name)
	if err != nil {
		return nil, err
	}
	return r.t.FS().Open(context.Background(), p)
}

func (r sshRoot) OpenFile(name string, flag int, perm fs.FileMode) (WFile, error) {
	p, err := r.path("open", name)
	if err != nil {
		return nil, err
	}
	var f *sftp.File
	err = r.t.do("open", p, func(c *sftp.Client) error {
		var err error
		if f, err = c.OpenFile(p, flag); err != nil {
			return err
		}
		if flag&os.O_CREATE != 0 {
			if err := f.Chmod(perm); err != nil {
				f.Close()
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (r sshRoot) ReadFile(name string) ([]byte, error) {
	p, err := r.path("open", name)
	if err != nil {
		return nil, err
	}
	return r.t.FS().ReadFile(context.Background(), p, 0)
}

func (r sshRoot) MkdirAll(name string, perm fs.FileMode) error {
	p, err := r.path("mkdir", name)
	if err != nil {
		return err
	}
	return r.t.FS().MkdirAll(context.Background(), p, perm)
}

func (r sshRoot) Remove(name string) error {
	p, err := r.path("remove", name)
	if err != nil {
		return err
	}
	return r.t.FS().Remove(context.Background(), p)
}

func (r sshRoot) Rename(oldname, newname string) error {
	o, err := r.path("rename", oldname)
	if err != nil {
		return err
	}
	n, err := r.path("rename", newname)
	if err != nil {
		return err
	}
	return r.t.FS().Rename(context.Background(), o, n)
}

// sshDirFS is an sshRoot as an fs.FS.
type sshDirFS struct{ r sshRoot }

func (f sshDirFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return f.r.Open(name)
}

func (f sshDirFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	infos, err := f.r.t.FS().ReadDir(context.Background(), path.Join(f.r.dir, name))
	if err != nil {
		return nil, err
	}
	entries := make([]fs.DirEntry, len(infos))
	for i, info := range infos {
		entries[i] = fs.FileInfoToDirEntry(info)
	}
	return entries, nil
}

func (f sshDirFS) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrInvalid}
	}
	return f.r.ReadFile(name)
}

func (f sshDirFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	return f.r.Stat(name)
}
