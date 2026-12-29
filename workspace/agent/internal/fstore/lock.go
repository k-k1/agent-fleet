package fstore

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// Lock keeps other processes that lock the same path out until unlock, creating the file and its
// directory when they are missing. It does not lock goroutines of a caller that shares the unlock.
// Use a file of its own: a lock on one that is replaced by a rename locks nothing.
func Lock(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			return func() { _ = f.Close() }, nil // closing releases it
		}
		if !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, err
		}
	}
}
