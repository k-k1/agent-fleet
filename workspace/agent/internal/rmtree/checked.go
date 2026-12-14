package rmtree

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// ErrStopped is RemoveAllInChecked's answer when keep said no: what was not yet removed stays.
var ErrStopped = errors.New("removal stopped")

// RemoveAllInChecked is RemoveAllIn that asks keep before every unlink and rmdir, and before
// each chmod of the read-only retry, and stops with ErrStopped at the first false. name is one
// child of parent.
//
// An os.Root follows its directory wherever it is moved, so a tree moved while one RemoveAll
// works through it is emptied where it went; keep is how the caller notices the move. The walk
// is os.Root.RemoveAll's own (removeAllFrom in the standard library's os/removeall_at.go), so
// it removes exactly what RemoveAllIn would: unlink first, a directory opened O_DIRECTORY |
// O_NOFOLLOW from its parent's descriptor, names read in batches, rmdir alone for the directory
// itself. Keep it that way when Go changes its walk. Between keep's answer and that one
// removal the window is still open: closing it needs the mover to wait.
func RemoveAllInChecked(parent *os.Root, name string, keep func() bool) error {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return &fs.PathError{Op: "RemoveAll", Path: name, Err: syscall.EINVAL}
	}
	return removeAllIn(parent, name, func(n string) error {
		dir, err := OpenPath(parent)
		if err != nil {
			return err
		}
		defer dir.Close()
		err = removeAllFrom(int(dir.Fd()), n, keep)
		if err != nil && !errors.Is(err, ErrStopped) && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}, keep)
}

// OpenPath opens root's own directory as an O_PATH descriptor, for the *at calls: unlike
// root.Open(".") it needs no read permission, which the root's descriptor does not need either
// (a cache made 0300 after it was listed can still be emptied).
func OpenPath(root *os.Root) (*os.File, error) {
	return root.OpenFile(".", unix.O_PATH|unix.O_DIRECTORY, 0)
}

// Test seams: before a directory is opened to be emptied, and the two calls whose errors decide
// how far the walk goes.
var (
	beforeOpenDir = func(name string) {}
	unlinkat      = unix.Unlinkat
	readdirnames  = func(f *os.File, n int) ([]string, error) { return f.Readdirnames(n) }
)

func removeAllFrom(parentFd int, base string, keep func() bool) error {
	if !keep() {
		return ErrStopped
	}
	err := ignoringEINTR(func() error { return unlinkat(parentFd, base, 0) })
	if err == nil || err == unix.ENOENT {
		return nil
	}
	// EISDIR: a directory to empty first. EPERM or EACCES: no write on the parent, but this may
	// still be a directory whose contents can go.
	if err != unix.EISDIR && err != unix.EPERM && err != unix.EACCES {
		return &fs.PathError{Op: "unlinkat", Path: base, Err: err}
	}
	uErr := err

	var recurseErr error
	for {
		const reqSize = 1024
		var respSize int

		beforeOpenDir(base)
		var fd int
		err := ignoringEINTR(func() (e error) {
			fd, e = unix.Openat(parentFd, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_DIRECTORY, 0)
			return e
		})
		if err != nil {
			if err == unix.ENOENT {
				return nil
			}
			if err == unix.ENOTSUP || err == unix.EOPNOTSUPP { // as Go's rootOpenDir reads them
				err = unix.ENOTDIR
			}
			if err == unix.ENOTDIR {
				return &fs.PathError{Op: "unlinkat", Path: base, Err: uErr}
			}
			if err == unix.ELOOP { // a link: not ours to follow
				err = uErr
			}
			recurseErr = &fs.PathError{Op: "openfdat", Path: base, Err: err}
			break
		}
		file := os.NewFile(uintptr(fd), base)

		for {
			numErr := 0
			names, readErr := readdirnames(file, reqSize)
			// Errors other than EOF stop the walk here, before the batch is used.
			if readErr != nil && readErr != io.EOF {
				file.Close()
				if errors.Is(readErr, fs.ErrNotExist) {
					return nil
				}
				return &fs.PathError{Op: "readdirnames", Path: base, Err: readErr}
			}
			respSize = len(names)
			for _, name := range names {
				err := removeAllFrom(fd, name, keep)
				if errors.Is(err, ErrStopped) {
					file.Close()
					return err
				}
				if err != nil {
					if pe, ok := err.(*fs.PathError); ok {
						pe.Path = base + "/" + pe.Path
					}
					numErr++
					if recurseErr == nil {
						recurseErr = err
					}
				}
			}
			// If any entry went, start a new listing; otherwise skip past this batch.
			if numErr != reqSize {
				break
			}
		}
		// Removing entries may reshuffle the directory, and reading on could skip some: reopen.
		file.Close()
		if respSize < reqSize {
			break
		}
	}

	if !keep() {
		return ErrStopped
	}
	unlinkErr := ignoringEINTR(func() error { return unlinkat(parentFd, base, unix.AT_REMOVEDIR) })
	if unlinkErr == nil || unlinkErr == unix.ENOENT {
		return nil
	}
	if recurseErr != nil {
		return recurseErr
	}
	return &fs.PathError{Op: "unlinkat", Path: base, Err: unlinkErr}
}

func ignoringEINTR(f func() error) error {
	for {
		if err := f(); err != unix.EINTR {
			return err
		}
	}
}
