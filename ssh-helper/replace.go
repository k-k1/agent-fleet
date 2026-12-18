package main

import (
	"os"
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
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(newPath, exe); err != nil {
		_ = os.Rename(old, exe)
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
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}
