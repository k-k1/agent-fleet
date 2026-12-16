package kiro

import (
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/installx"
)

// The launch guard's `install-kiro` runs in the session's pane before the TUI. While it runs it
// holds a flock on a file named after that pane, so the Agent can tell an installing launch from
// one whose composer is merely late. A lock, not the pane's text: it cannot be left behind by a
// killed install, and no later screen can look like it.

// tmuxPaneID is the shape of $TMUX_PANE, which becomes a file name.
var tmuxPaneID = regexp.MustCompile(`^%[0-9]+$`)

func paneInstallLockPath(paneID string) string {
	return filepath.Join(installx.ShareDir(), "kiro-installing", paneID)
}

// HoldPaneInstall marks paneID as installing until the returned func is called or the process
// ends. Best effort: a pane that cannot be marked only loses the refusal.
func HoldPaneInstall(paneID string) (release func()) {
	release = func() {}
	if !tmuxPaneID.MatchString(paneID) {
		return release
	}
	path := paneInstallLockPath(paneID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return release
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return release
	}
	// Blocking: a probe holds its shared lock only for an instant.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return release
	}
	// Once: a second call would remove the file a later holder of this pane id has locked.
	return sync.OnceFunc(func() {
		// Removed while still locked, so no probe finds an unlocked leftover to clean up.
		_ = os.Remove(path)
		_ = f.Close()
	})
}

// PaneInstalling reports that paneID's launch guard is still running. The probe takes a shared
// lock, so that two probes at once do not read each other as an install.
func PaneInstalling(paneID string) bool {
	if !tmuxPaneID.MatchString(paneID) {
		return false
	}
	f, err := os.Open(paneInstallLockPath(paneID))
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == syscall.EWOULDBLOCK
}
