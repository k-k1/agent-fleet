package kiro

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPaneInstallingFollowsTheHold(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if PaneInstalling("%7") {
		t.Fatal("installing before anything held the pane")
	}
	release := HoldPaneInstall("%7")
	if !PaneInstalling("%7") {
		t.Error("not installing while held")
	}
	if PaneInstalling("%8") {
		t.Error("another pane reads as installing")
	}
	release()
	if PaneInstalling("%7") {
		t.Error("still installing after the release")
	}
}

// A killed install leaves its file behind unlocked, and a probe running at the same moment holds
// only a shared lock: neither is an install.
func TestPaneInstallingIgnoresAnUnheldFileAndAnotherProbe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := paneInstallLockPath("%7")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	other, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	if PaneInstalling("%7") {
		t.Error("another probe read as an install")
	}
}

func TestPaneInstallTakesNothingButAPaneID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, id := range []string{"", "7", "%", "%7/..", "../%7"} {
		release := HoldPaneInstall(id)
		if PaneInstalling(id) {
			t.Errorf("%q: installing", id)
		}
		release()
	}
}

// The launch guard marks its own pane ($TMUX_PANE) for as long as it runs, the version probe
// included: the stub records that the mark is there when it is executed.
func TestRunInstallMarksItsPane(t *testing.T) {
	binDir := fakeKiroHome(t, "2.14.2", "2.14.2")
	seen := filepath.Join(t.TempDir(), "seen")
	script := "#!/bin/sh\ncase \"$1\" in --version) [ -e '" + paneInstallLockPath("%9") + "' ] && : >'" + seen +
		"'; echo 'kiro-cli 2.14.2';; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "kiro-cli"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_PANE", "%9")
	RunInstall([]string{"--if-needed"})
	if _, err := os.Stat(seen); err != nil {
		t.Errorf("the pane was not marked while the guard ran: %v", err)
	}
	if PaneInstalling("%9") {
		t.Error("the mark outlived the guard")
	}
}
