package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// replaceBinary puts newPath in place of exe. On Unix a rename over the running file is atomic and
// safe. Windows cannot overwrite a running program but can rename it, so the old file moves to
// exe+".old" first, the new one takes its name, and the next start removes the leftover. When the
// second step fails the first is undone.
func replaceBinary(goos, exe, newPath string) error {
	if goos != "windows" {
		return os.Rename(newPath, exe)
	}
	old := exe + ".old"
	if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("a previous update's %s cannot be removed: %w", old, err)
	}
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(newPath, exe); err != nil {
		if rerr := os.Rename(old, exe); rerr != nil {
			return fmt.Errorf("%w; and the old program could not be put back (it is at %s): %v", err, old, rerr)
		}
		return err
	}
	return nil
}

// removeStaleBinary deletes the previous version a Windows update left behind. It is the only
// thing the next start does about an update.
func removeStaleBinary() {
	if runtime.GOOS != "windows" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if r, err := absResolved(exe); err == nil {
		exe = r
	}
	// Under the same lock as the install, so an update in progress keeps its .old; and without
	// creating anything: a program that never updated has no .old and no lock to take.
	dir, err := os.UserConfigDir()
	if err != nil {
		return
	}
	s := &store{root: filepath.Join(dir, "af-ssh-helper")}
	release, err := s.lockOpt(s.root, updateLockName(exe), 0, false)
	if err != nil {
		return
	}
	defer release()
	_ = os.Remove(exe + ".old")
}

// updateLockName is the lock one installed program is updated and cleaned up under.
func updateLockName(exe string) string {
	sum := sha256.Sum256([]byte(exe))
	return "update-" + hex.EncodeToString(sum[:6]) + ".lock"
}
