//go:build !windows

package main

import (
	"fmt"
	"os"
	"syscall"
)

// restrictToUser narrows a secret file to its owner. The files are created with 0600 already; this
// is the repair step after a copy or an odd umask never widens it.
func restrictToUser(path string) error { return os.Chmod(path, 0o600) }

// checkPrivate refuses a secret that another account could read: a regular file, owned by the
// running user, with no group or other bits.
func checkPrivate(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is accessible by other users (mode %04o); run chmod 600 on it or sign in again", path, fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	return nil
}
