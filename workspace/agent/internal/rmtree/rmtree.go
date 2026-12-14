// Package rmtree removes a directory tree that holds directories the owner cannot write to.
package rmtree

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// RemoveAll is os.RemoveAll that also gets through read-only directories. A tool may leave
// them behind (Go's module cache is mode 0555), and os.RemoveAll cannot unlink inside one, so
// without this the removal fails with EACCES on every attempt and the folder stays for good.
//
// Only a permission failure triggers the second pass: every directory under p gets owner
// read, write and search, then the removal is retried. The walk does not follow symlinks (a
// link is neither descended into nor chmod'ed). A directory on another device (a mount) is
// never opened up, and a tree that holds one is not retried at all: the retry's os.RemoveAll
// would walk into the mount, and what lives behind it is not the target's to delete. The first
// error is returned instead, as before. A bind mount from the same device cannot be told apart
// by device number and is not detected. Files are never chmod'ed: unlinking needs write on the
// parent directory, not on the file.
//
// Not a defence against a process that rewrites the tree while it is being removed: the
// chmod goes by path, so a directory swapped for a symlink between the check and the chmod
// would be followed. Callers hold the folder out of use first (the delete mark, the trash).
func RemoveAll(p string) error {
	p = filepath.Clean(p)
	parent, err := os.OpenRoot(filepath.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	return RemoveAllIn(parent, filepath.Base(p))
}

// RemoveAllIn applies the read-only directory retry relative to an already opened parent.
func RemoveAllIn(parent *os.Root, name string) error {
	return removeAllIn(parent, name, parent.RemoveAll, func() bool { return true })
}

// ErrStopped is RemoveAllInChecked's answer when keep said no: what was not yet removed stays.
var ErrStopped = errors.New("removal stopped")

// RemoveAllInChecked is RemoveAllIn that asks keep before every unlink and rmdir, and before
// the read-only retry opens a tree up, and stops with ErrStopped at the first false.
//
// An os.Root follows its directory wherever it is moved, so a tree moved while one RemoveAll
// works through it is emptied where it went; keep is how the caller notices the move. It removes
// only what RemoveAllIn would, a single entry at a time. Between keep's answer and that one
// removal the window is still open: closing it needs the mover to wait.
func RemoveAllInChecked(parent *os.Root, name string, keep func() bool) error {
	return removeAllIn(parent, name, func(n string) error { return removeChecked(parent, n, keep) }, keep)
}

func removeAllIn(parent *os.Root, name string, removeAll func(string) error, keep func() bool) error {
	err := removeAll(name)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if !keep() {
		return ErrStopped
	}
	var root uint64
	if fi, serr := parent.Lstat(name); serr == nil && fi.IsDir() {
		root = devOf(fi)
	} else {
		return err
	}
	crossed := false
	_ = fs.WalkDir(parent.FS(), name, func(q string, d fs.DirEntry, werr error) error {
		if werr != nil || !d.IsDir() { // d.IsDir() is false for a symlink, even one to a directory
			return nil
		}
		// The callback runs before WalkDir reads the directory, so a 0300 or 0000 one is
		// opened up in time to be listed.
		fi, serr := parent.Lstat(q)
		if serr != nil || !fi.IsDir() {
			return nil
		}
		if devOf(fi) != root {
			crossed = true
			return fs.SkipDir // a mount point: leave it and what it holds alone
		}
		_ = parent.Chmod(q, fi.Mode().Perm()|0o700)
		return nil
	})
	if crossed {
		return err
	}
	return removeAll(name)
}

// removeChecked removes name under parent depth first, asking keep before each removal. Like
// os.Root.RemoveAll it never follows a link: a directory is opened only when it is the one just
// examined, and the first error is returned after the rest has been tried.
func removeChecked(parent *os.Root, name string, keep func() bool) error {
	fi, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var first error
	if fi.IsDir() {
		if first = removeChildren(parent, name, fi, keep); errors.Is(first, ErrStopped) {
			return first
		}
	}
	if !keep() {
		return ErrStopped
	}
	if err := parent.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
		first = err
	}
	return first
}

func removeChildren(parent *os.Root, name string, fi fs.FileInfo, keep func() bool) error {
	dir, err := parent.OpenRoot(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	// OpenRoot follows a link that took name's place since the Lstat: empty only what was looked at.
	if got, err := dir.Stat("."); err != nil || !os.SameFile(fi, got) {
		return &fs.PathError{Op: "remove", Path: name, Err: errChanged}
	}
	ents, first := fs.ReadDir(dir.FS(), ".")
	for _, e := range ents {
		err := removeChecked(dir, e.Name(), keep)
		if errors.Is(err, ErrStopped) {
			return err
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

var errChanged = errors.New("replaced while being removed")

// devOf is the device a file lives on; a seam so a test can stand in for a mount point, which
// an unprivileged test cannot create. A file whose device cannot be read counts as device 0.
var devOf = func(fi fs.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}
