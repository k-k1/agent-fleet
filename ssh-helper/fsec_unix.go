//go:build !windows

package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// createPrivate makes a new, empty file that only the user can open, in one step: O_EXCL so an
// existing name (or a planted link) is never reused, and 0600 so there is no window in which it is
// wider. The mode is then set again on the open handle: the umask can only narrow what open(2)
// creates, and a umask that clears the owner's read bit would give a file its owner cannot read,
// which a key that replaces a readable one must never be. A failure removes the empty file.
func createPrivate(dir string) (*os.File, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".tmp-"+hex.EncodeToString(b[:])), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

// openPrivate opens a secret for reading and judges the file it actually opened: not a link, a
// regular file, owned by the running user, with no group or other bits. The checks use the open
// descriptor, so the file cannot be swapped between the check and the read.
func openPrivate(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	switch {
	case !fi.Mode().IsRegular():
		err = fmt.Errorf("%s is not a regular file", path)
	case fi.Mode().Perm()&0o077 != 0:
		err = fmt.Errorf("%s is accessible by other users (mode %04o); run chmod 600 on it or sign in again", path, fi.Mode().Perm())
	default:
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
			err = fmt.Errorf("%s belongs to another user", path)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// makePrivateDir creates a directory only the user can enter. An existing one is left to
// checkPrivateDir.
func makePrivateDir(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// checkPrivateDir refuses a directory that is a link, belongs to someone else or lets others in.
// A directory that does not exist is reported as such (errors.Is fs.ErrNotExist).
func checkPrivateDir(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory (or is a link)", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is accessible by other users (mode %04o); run chmod 700 on it", path, fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	return nil
}

// tryLock takes an exclusive lock on an open file without waiting.
func tryLock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errLocked
	}
	return err
}

func unlock(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// openLockFile opens (and with create, makes) a lock file without following a link in the last
// component.
func openLockFile(path string, create bool) (*os.File, error) {
	flags := os.O_RDWR | syscall.O_NOFOLLOW
	if create {
		flags |= os.O_CREATE
	}
	return os.OpenFile(path, flags, 0o600)
}

// replaceFile puts from in place of to. rename(2) is atomic: a reader that has the old file open keeps
// the old contents, and a later open sees the new ones, never a missing name.
func replaceFile(from, to string) error { return os.Rename(from, to) }

// syncDir makes a rename in dir durable: without it the name can come back as the old file, or as
// neither, after a power loss that follows the rename.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
